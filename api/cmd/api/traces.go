package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TraceSpan is one OTel span of a run, flattened for the dashboard waterfall.
type TraceSpan struct {
	ID         string            `json:"id"`
	Parent     string            `json:"parent,omitempty"`
	Name       string            `json:"name"`
	Service    string            `json:"service"`
	Kind       string            `json:"kind,omitempty"`
	OffsetMS   float64           `json:"offsetMs"`
	DurationMS float64           `json:"durationMs"`
	Depth      int               `json:"depth"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

type otlpValue struct {
	StringValue string  `json:"stringValue"`
	IntValue    string  `json:"intValue"`
	BoolValue   bool    `json:"boolValue"`
	DoubleValue float64 `json:"doubleValue"`
}

func (v otlpValue) text() string {
	switch {
	case v.StringValue != "":
		return v.StringValue
	case v.IntValue != "":
		return v.IntValue
	case v.BoolValue:
		return "true"
	case v.DoubleValue != 0:
		return strconv.FormatFloat(v.DoubleValue, 'f', -1, 64)
	}
	return ""
}

type otlpKV struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpSpan struct {
	SpanID     string   `json:"spanId"`
	ParentID   string   `json:"parentSpanId"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Start      string   `json:"startTimeUnixNano"`
	End        string   `json:"endTimeUnixNano"`
	Attributes []otlpKV `json:"attributes"`
}

type otlpBatch struct {
	Resource struct {
		Attributes []otlpKV `json:"attributes"`
	} `json:"resource"`
	ScopeSpans []struct {
		Spans []otlpSpan `json:"spans"`
	} `json:"scopeSpans"`
}

// hexID converts the base64 span ids of OTLP/JSON to the hex form used everywhere
// else, so a trace id copied from the dashboard also works against Tempo directly.
func hexID(value string) string {
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return value
	}
	return hex.EncodeToString(raw)
}

// fetchTrace reads a trace from Tempo as OTLP/JSON. Tempo is an optional
// dependency: an unreachable store is an error, never a silently empty trace.
func (a api) fetchTrace(ctx context.Context, traceID string) ([]otlpBatch, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.tempoURL+"/api/traces/"+traceID, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.traceClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("trace store unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("trace store returned %s", resp.Status)
	}
	var doc struct {
		Batches []otlpBatch `json:"batches"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("trace store response: %w", err)
	}
	return doc.Batches, nil
}

func (a api) getRunTrace(w http.ResponseWriter, r *http.Request) {
	traceID, err := a.store.RunTraceID(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "run not found")
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	if traceID == "" {
		writeError(w, 404, "run has no trace id")
		return
	}
	batches, err := a.fetchTrace(r.Context(), traceID)
	if err != nil {
		writeError(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"traceId": traceID, "spans": flattenTrace(batches)})
}

type traceEntry struct {
	span  TraceSpan
	start int64
}

// flattenTrace turns OTLP resource batches into a waterfall: parents first with
// their children below them, offsets measured from the earliest span.
func flattenTrace(batches []otlpBatch) []TraceSpan {
	entries := []traceEntry{}
	for _, batch := range batches {
		service := ""
		for _, attr := range batch.Resource.Attributes {
			if attr.Key == "service.name" {
				service = attr.Value.text()
			}
		}
		for _, scope := range batch.ScopeSpans {
			for _, span := range scope.Spans {
				start, err := strconv.ParseInt(span.Start, 10, 64)
				if err != nil {
					continue
				}
				end, err := strconv.ParseInt(span.End, 10, 64)
				if err != nil || end < start {
					end = start
				}
				attrs := map[string]string{}
				for _, attr := range span.Attributes {
					if value := attr.Value.text(); value != "" {
						attrs[attr.Key] = value
					}
				}
				entries = append(entries, traceEntry{
					span: TraceSpan{
						ID:         hexID(span.SpanID),
						Parent:     hexID(span.ParentID),
						Name:       span.Name,
						Service:    service,
						Kind:       strings.TrimPrefix(span.Kind, "SPAN_KIND_"),
						DurationMS: float64(end-start) / 1e6,
						Attributes: attrs,
					},
					start: start,
				})
			}
		}
	}
	if len(entries) == 0 {
		return []TraceSpan{}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].start < entries[j].start })

	present := map[string]bool{}
	for _, entry := range entries {
		present[entry.span.ID] = true
	}
	children := map[string][]traceEntry{}
	roots := []traceEntry{}
	for _, entry := range entries {
		if entry.span.Parent == "" || !present[entry.span.Parent] {
			roots = append(roots, entry)
			continue
		}
		children[entry.span.Parent] = append(children[entry.span.Parent], entry)
	}

	origin := entries[0].start
	out := make([]TraceSpan, 0, len(entries))
	var walk func(entry traceEntry, depth int)
	walk = func(entry traceEntry, depth int) {
		span := entry.span
		span.Depth = depth
		span.OffsetMS = float64(entry.start-origin) / 1e6
		out = append(out, span)
		for _, child := range children[span.ID] {
			walk(child, depth+1)
		}
	}
	for _, root := range roots {
		walk(root, 0)
	}
	return out
}
