package guardeval

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
)

func compileOutputEngine(t testing.TB, action guardrail.Action, config string) *guardrails.Engine {
	t.Helper()
	engine, err := guardrails.Compile(
		[]guardrails.Entry{{GuardrailID: "g1", RevisionID: "r1", Phase: guardrail.Output, Action: action}},
		map[string]guardrails.Revision{
			"r1": {
				ID:            "r1",
				Revision:      1,
				GuardrailID:   "g1",
				ProjectID:     "p1",
				Name:          "output-guard",
				Type:          guardrails.Kind("builtin.regex"),
				Configuration: json.RawMessage(config),
				TimeoutMS:     1000,
				OnError:       guardrail.FailClosed,
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func makeResponsesPayload(size int, text string) []byte {
	padding := ""
	if len(text) < size {
		padding = strings.Repeat("a", size-len(text))
	}
	return fmt.Appendf(nil, `{"id":"resp_1","object":"response","status":"completed","model":"team-route","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":10,"output_tokens":20,"total_tokens":30}}`, text+padding)
}

func TestInspectOutputReusesDocumentAndFallsBack(t *testing.T) {
	t.Parallel()
	engine := compileOutputEngine(t, guardrail.Redact, `{"rules":[{"id":"secret","pattern":"SECRET-[0-9]+"}]}`)

	t.Run("reuses valid document without reparsing raw body", func(t *testing.T) {
		t.Parallel()
		raw := makeResponsesPayload(128, "hello clean world ")
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		inspection := Inspection{
			State:  &State{Engine: engine, Context: t.Context(), masks: &guardrails.Masking{}},
			Route:  "team-route",
			Family: wire.Responses,
		}
		// Pass intentionally malformed raw bytes alongside the valid document;
		// if InspectOutput called oif.ParseJSON on body it would fail with ErrSurface.
		sentinelBody := []byte("{malformed")
		outBody, outDoc, err := inspection.InspectOutput(sentinelBody, doc)
		if err != nil {
			t.Fatalf("InspectOutput failed: %v", err)
		}
		if string(outBody) != string(sentinelBody) {
			t.Fatalf("expected original body to be returned unchanged, got %q", outBody)
		}
		if !outDoc.Valid() || outDoc.Raw() != doc.Raw() {
			t.Fatalf("expected carried document to be preserved")
		}
	})

	t.Run("returns updated document when output text changes", func(t *testing.T) {
		t.Parallel()
		raw := makeResponsesPayload(64, "token is SECRET-42 ")
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		inspection := Inspection{
			State:  &State{Engine: engine, Context: t.Context(), masks: &guardrails.Masking{}},
			Route:  "team-route",
			Family: wire.Responses,
		}
		outBody, outDoc, err := inspection.InspectOutput([]byte("{malformed"), doc)
		if err != nil {
			t.Fatalf("InspectOutput failed: %v", err)
		}
		if !outDoc.Valid() || outDoc.Raw() != string(outBody) {
			t.Fatalf("expected valid updated document matching output bytes")
		}
		if strings.Contains(string(outBody), "SECRET-42") {
			t.Fatalf("expected SECRET-42 to be redacted: %s", outBody)
		}
	})

	t.Run("falls back to ParseJSON when document is unset", func(t *testing.T) {
		t.Parallel()
		raw := makeResponsesPayload(64, "hello fallback ")
		inspection := Inspection{
			State:  &State{Engine: engine, Context: t.Context(), masks: &guardrails.Masking{}},
			Route:  "team-route",
			Family: wire.Responses,
		}
		outBody, outDoc, err := inspection.InspectOutput(raw, oif.Document{})
		if err != nil {
			t.Fatalf("InspectOutput fallback failed: %v", err)
		}
		if string(outBody) != string(raw) {
			t.Fatalf("unexpected body change")
		}
		if !outDoc.Valid() || outDoc.Raw() != string(raw) {
			t.Fatalf("expected fallback to return newly parsed document")
		}
	})

	t.Run("enforces MaxContentBytes against carried document length", func(t *testing.T) {
		t.Parallel()
		oversized := makeResponsesPayload(guardrails.MaxContentBytes+64, "oversized ")
		doc, err := oif.ParseJSON(oversized, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(oversized) + 1024})
		if err != nil {
			t.Fatal(err)
		}
		inspection := Inspection{
			State:  &State{Engine: engine, Context: t.Context(), masks: &guardrails.Masking{}},
			Route:  "team-route",
			Family: wire.Responses,
		}
		_, _, err = inspection.InspectOutput(oversized, doc)
		if !errors.Is(err, guardrails.ErrSurface) {
			t.Fatalf("got err=%v, want guardrails.ErrSurface", err)
		}
	})
}

func BenchmarkInspectOutput(b *testing.B) {
	engine := compileOutputEngine(b, guardrail.Redact, `{"rules":[{"id":"secret","pattern":"SECRET-[0-9]+"}]}`)
	for _, size := range []int{4 << 10, 64 << 10} {
		raw := makeResponsesPayload(size, "hello clean world ")
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("%dKiB/carried_doc", size>>10), func(b *testing.B) {
			inspection := Inspection{
				State:  &State{Engine: engine, Context: b.Context(), masks: &guardrails.Masking{}},
				Route:  "team-route",
				Family: wire.Responses,
			}
			b.ReportAllocs()
			for b.Loop() {
				inspection.State.all = inspection.State.all[:0]
				if _, _, err := inspection.InspectOutput(raw, doc); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKiB/bytes_only", size>>10), func(b *testing.B) {
			inspection := Inspection{
				State:  &State{Engine: engine, Context: b.Context(), masks: &guardrails.Masking{}},
				Route:  "team-route",
				Family: wire.Responses,
			}
			b.ReportAllocs()
			for b.Loop() {
				inspection.State.all = inspection.State.all[:0]
				if _, _, err := inspection.InspectOutput(raw, oif.Document{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
