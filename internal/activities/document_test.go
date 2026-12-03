package activities

import "testing"

func TestDetectLanguage(t *testing.T) {
	cases := map[string]string{
		"Hello durable workflow":        "en",
		"Bonjour, le document français": "fr",
		"これは日本語の文書です":                   "ja",
	}
	for text, want := range cases {
		if got := detectLanguage(text); got != want {
			t.Errorf("detectLanguage(%q)=%q, want %q", text, got, want)
		}
	}
}

// A Japanese page normally contains Latin tokens (PDF, worker names), so script
// detection has to weigh kana rather than count letters.
func TestDetectLanguageKeepsJapaneseWithLatinLoanwords(t *testing.T) {
	if got := detectLanguage("文書パイプラインは PDF を受け取り、OCR を実行します"); got != "ja" {
		t.Errorf("mixed-script page detected as %q, want %q", got, "ja")
	}
}

func TestCloseCJKSpaces(t *testing.T) {
	cases := map[string]string{
		// tesseract emits one space per glyph on a CJK page.
		"四 半 期 運 用 ノ ー ト": "四半期運用ノート",
		// Only spaces between two CJK glyphs are artefacts.
		"は PDF ま た は": "は PDF または",
		"hello world": "hello world",
	}
	for line, want := range cases {
		if got := closeCJKSpaces(line); got != want {
			t.Errorf("closeCJKSpaces(%q)=%q, want %q", line, got, want)
		}
	}
}
