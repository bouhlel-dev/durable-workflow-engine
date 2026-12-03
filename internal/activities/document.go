package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// maxPages bounds how much of a document one step will OCR, so a 2 000-page
// upload cannot hold a lease open past its timeout.
const maxPages = 12

// DocumentExtract performs language-aware OCR. Tesseract is installed with
// English, French, and Japanese language packs in the worker image.
type DocumentExtract struct{}

func (DocumentExtract) Execute(ctx context.Context, req Request) (json.RawMessage, error) {
	var input struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(req.Input, &input); err != nil {
		return nil, err
	}
	if input.Path == "" {
		return nil, fmt.Errorf("document.extract needs input.path")
	}
	path, err := resolveArtifact(input.Path)
	if err != nil {
		return nil, err
	}
	pages, cleanup, err := preparePages(ctx, path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	parts := make([]string, 0, len(pages))
	for _, page := range pages {
		text, err := ocr(ctx, page)
		if err != nil {
			return nil, err
		}
		if text != "" {
			parts = append(parts, text)
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if text == "" {
		return nil, fmt.Errorf("OCR produced no text from %d page(s); check the language packs and image quality", len(pages))
	}
	languages := map[string]int{"en": 0, "fr": 0, "ja": 0}
	for _, page := range parts {
		languages[detectLanguage(page)]++
	}
	detected := "en"
	for _, code := range []string{"ja", "fr", "en"} {
		if languages[code] > languages[detected] {
			detected = code
		}
	}
	return json.Marshal(map[string]any{
		"text":             text,
		"pages":            len(pages),
		"characters":       len([]rune(text)),
		"detectedLanguage": detected,
		"idempotencyKey":   req.IdempotencyKey,
	})
}

// resolveArtifact confines OCR to the shared artifact volume: a run input is
// caller-supplied and must not become an arbitrary file read on the worker.
func resolveArtifact(raw string) (string, error) {
	root, err := filepath.Abs(env("ARTIFACT_DIR", "/data"))
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("invalid document path")
	}
	if target != root && !strings.HasPrefix(target, root+string(filepath.Separator)) {
		return "", fmt.Errorf("document path must be inside the artifact volume %s", root)
	}
	if _, err = os.Stat(target); err != nil {
		return "", fmt.Errorf("document not readable: %w", err)
	}
	return target, nil
}

// preparePages returns the raster images to OCR. PDFs are rendered per page;
// images are used directly.
func preparePages(ctx context.Context, path string) ([]string, func(), error) {
	noop := func() {}
	if !strings.EqualFold(filepath.Ext(path), ".pdf") {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".jpg", ".jpeg", ".tif", ".tiff":
			return []string{path}, noop, nil
		default:
			return nil, noop, fmt.Errorf("unsupported document type %q", filepath.Ext(path))
		}
	}
	dir, err := os.MkdirTemp("", "workflow-ocr-")
	if err != nil {
		return nil, noop, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	target := filepath.Join(dir, "page")
	// 300 DPI is the practical floor for reliable Japanese kana on scanned pages.
	if out, err := exec.CommandContext(ctx, "pdftoppm", "-png", "-r", "300", "-l", fmt.Sprint(maxPages), path, target).CombinedOutput(); err != nil {
		defer cleanup()
		return nil, noop, fmt.Errorf("render PDF: %w: %s", err, out)
	}
	pages, err := filepath.Glob(filepath.Join(dir, "page-*.png"))
	if err != nil || len(pages) == 0 {
		defer cleanup()
		return nil, noop, fmt.Errorf("PDF produced no renderable pages")
	}
	return pages, cleanup, nil
}

var ocrNoise = regexp.MustCompile(`[ \t]+`)

func ocr(ctx context.Context, image string) (string, error) {
	// psm 6 (uniform block) is measurably better than the default segmented mode
	// on CJK pages, which tessellate poorly when split into columns.
	out, err := exec.CommandContext(ctx, "tesseract", image, "stdout", "-l", "eng+fra+jpn", "--psm", "6").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("OCR: %w: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(closeCJKSpaces(ocrNoise.ReplaceAllString(line, " ")), " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), nil
}

// closeCJKSpaces removes the inter-glyph spaces tesseract inserts between
// characters of the same CJK run. They are an OCR artefact, not word separators,
// and leaving them makes downstream translation and summaries read as broken
// text. Spaces next to Latin words are preserved.
func closeCJKSpaces(line string) string {
	runes := []rune(line)
	out := make([]rune, 0, len(runes))
	for i, r := range runes {
		if (r == ' ' || r == '\t') && len(out) > 0 && isCJK(out[len(out)-1]) {
			if next := nextNonSpace(runes, i+1); next >= 0 && isCJK(runes[next]) {
				continue
			}
		}
		out = append(out, r)
	}
	return string(out)
}

func nextNonSpace(runes []rune, from int) int {
	for i := from; i < len(runes); i++ {
		if runes[i] != ' ' && runes[i] != '\t' {
			return i
		}
	}
	return -1
}

func isCJK(r rune) bool {
	switch {
	case r >= 0x3000 && r <= 0x30FF, // CJK punctuation, hiragana, katakana
		r >= 0x3400 && r <= 0x4DBF, // extension A
		r >= 0x4E00 && r <= 0x9FFF, // unified ideographs
		r >= 0xF900 && r <= 0xFAFF, // compatibility ideographs
		r >= 0xFF66 && r <= 0xFF9F: // halfwidth katakana
		return true
	}
	return false
}

// detectLanguage classifies by script first: kana is unambiguous, so Japanese
// text that also contains Latin loanwords is still reported as ja.
func detectLanguage(text string) string {
	var kana, han, accents int
	var letters int
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.In(r, unicode.Han):
			han++
		case unicode.IsLetter(r):
			letters++
			if strings.ContainsRune("àâäçéèêëîïôöùûüÿœæ", unicode.ToLower(r)) {
				accents++
			}
		}
	}
	if kana > 0 || han*3 > letters {
		return "ja"
	}
	if accents*8 > letters || containsFrenchWord(text) {
		return "fr"
	}
	return "en"
}

var frenchWords = regexp.MustCompile(`(?i)\b(le|la|les|des|du|une|est|sont|pour|avec|dans|bonjour|merci|français|également)\b`)

func containsFrenchWord(text string) bool {
	return frenchWords.MatchString(text)
}

type Translate struct{}

func (Translate) Execute(ctx context.Context, req Request) (json.RawMessage, error) {
	var in struct {
		Text           string `json:"text"`
		SourceLanguage string `json:"sourceLanguage"`
		TargetLanguage string `json:"targetLanguage"`
	}
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return nil, err
	}
	if in.Text == "" {
		return nil, fmt.Errorf("document.translate needs input.text")
	}
	if in.TargetLanguage == "" {
		return nil, fmt.Errorf("document.translate needs input.targetLanguage")
	}
	if !supported(in.TargetLanguage) {
		return nil, fmt.Errorf("unsupported target language %q", in.TargetLanguage)
	}
	text := in.Text
	if in.SourceLanguage != in.TargetLanguage {
		generated, err := chat(ctx, fmt.Sprintf("Translate the following %s text into %s. Preserve line breaks and document structure. Return only the translation.\n\n%s",
			in.SourceLanguage, in.TargetLanguage, in.Text), req.IdempotencyKey)
		if err != nil {
			return nil, err
		}
		// Without an LLM endpoint the pipeline still completes deterministically
		// so the durability behaviour is demonstrable offline.
		text = generated
		if strings.TrimSpace(text) == "" {
			text = offlineTranslation(in.Text, in.TargetLanguage)
		}
	}
	return json.Marshal(map[string]any{
		"text":           text,
		"sourceLanguage": in.SourceLanguage,
		"targetLanguage": in.TargetLanguage,
		"translated":     in.SourceLanguage != in.TargetLanguage,
		"engine":         engine(),
		"idempotencyKey": req.IdempotencyKey,
	})
}

func supported(code string) bool {
	return code == "en" || code == "fr" || code == "ja"
}
func engine() string {
	if os.Getenv("LLM_ENDPOINT") == "" {
		return "offline"
	}
	return env("LLM_MODEL", "gpt-4o-mini")
}

// offlineTranslation keeps the demo runnable without credentials. It marks the
// target language instead of pretending to translate.
func offlineTranslation(text, target string) string {
	return "[" + strings.ToUpper(target) + "] " + text
}

type Summarize struct{}

func (Summarize) Execute(ctx context.Context, req Request) (json.RawMessage, error) {
	var in struct {
		Text     string `json:"text"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Text) == "" {
		return nil, fmt.Errorf("document.summarize needs input.text")
	}
	summary, err := chat(ctx, "Summarize the following text in its original language in at most 60 words. Return only the summary.\n\n"+in.Text, req.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(summary) == "" {
		summary = truncateWords(in.Text, in.Language, 60)
	}
	return json.Marshal(map[string]any{
		"summary":        summary,
		"language":       in.Language,
		"engine":         engine(),
		"idempotencyKey": req.IdempotencyKey,
	})
}

// truncateWords keeps the leading sentences. Japanese is not space-delimited, so
// it is truncated by character instead of by whitespace token.
func truncateWords(text, language string, limit int) string {
	if language == "ja" {
		runes := []rune(text)
		if len(runes) > limit*2 {
			return string(runes[:limit*2]) + "…"
		}
		return text
	}
	words := strings.Fields(text)
	if len(words) > limit {
		return strings.Join(words[:limit], " ") + "…"
	}
	return text
}

func chat(ctx context.Context, prompt, key string) (string, error) {
	endpoint := os.Getenv("LLM_ENDPOINT")
	if endpoint == "" {
		return "", nil
	}
	payload, _ := json.Marshal(map[string]any{
		"model":       env("LLM_MODEL", "gpt-4o-mini"),
		"messages":    []map[string]string{{"role": "user", "content": prompt}},
		"temperature": 0,
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	// The step idempotency key lets a compliant provider deduplicate the retry
	// that follows a reclaimed lease.
	request.Header.Set("Idempotency-Key", key)
	if token := os.Getenv("LLM_API_KEY"); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 90 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return "", fmt.Errorf("LLM returned %s: %s", response.Status, truncateForError(body))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err = json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("LLM response was not JSON: %s", truncateForError(body))
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("LLM returned no choices")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

func truncateForError(body []byte) string {
	if len(body) > 400 {
		return string(body[:400]) + "…"
	}
	return string(body)
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
