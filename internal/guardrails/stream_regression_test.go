package guardrails

import (
	"errors"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"strings"
	"testing"
)

func TestStreamKeywordWaitsForWordBoundary(t *testing.T) {
	for _, action := range []guardrailpolicy.Action{guardrailpolicy.Block, guardrailpolicy.Redact} {
		for _, suffix := range []string{"alogue", "é", "_name", "1", ""} {
			t.Run(string(action)+"/"+suffix, func(t *testing.T) {
				engine := testEngine(t, "builtin.keywords", `{"words":["cat"]}`, guardrailpolicy.OutputStream, action, false, nil)
				stream, err := NewStream(engine, Evaluation{}, 1024)
				if err != nil {
					t.Fatal(err)
				}
				stream.SegmentRewriter(func(_ []byte, texts map[string]string) ([]byte, error) { return []byte(texts["stream"]), nil })
				if out, err := stream.PushSegments(t.Context(), []byte("cat"), []Delta{{ID: "stream", Text: "cat"}}); err != nil || len(out) != 0 {
					t.Fatalf("acted on an unconfirmed word boundary: %q %v", out, err)
				}
				var output strings.Builder
				if suffix != "" {
					out, err := stream.PushSegments(t.Context(), []byte(suffix), []Delta{{ID: "stream", Text: suffix}})
					if err != nil {
						t.Fatal(err)
					}
					for _, frame := range out {
						output.Write(frame)
					}
				}
				out, err := stream.Finish(t.Context())
				if suffix == "" && action == guardrailpolicy.Block {
					if !errors.Is(err, ErrBlocked) {
						t.Fatalf("did not block final word: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, frame := range out {
					output.Write(frame)
				}
				want := "cat" + suffix
				if suffix == "" {
					want = "[REDACTED]"
				}
				if output.String() != want {
					t.Fatalf("got %q, want %q", output.String(), want)
				}
			})
		}
	}
	engine := testEngine(t, "builtin.keywords", `{"words":["cat"]}`, guardrailpolicy.OutputStream, guardrailpolicy.Block, false, nil)
	stream, _ := NewStream(engine, Evaluation{}, 1024)
	_, _ = stream.PushSegments(t.Context(), []byte("cat"), []Delta{{ID: "stream", Text: "cat"}})
	if _, err := stream.PushSegments(t.Context(), []byte(" "), []Delta{{ID: "stream", Text: " "}}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("did not block a confirmed word: %v", err)
	}
}

func TestMonitorAndAnnotateKeywordsDoNotPinPausedChannels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		action  guardrailpolicy.Action
		monitor bool
	}{
		{"monitor", guardrailpolicy.Block, true},
		{"annotate", guardrailpolicy.Annotate, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := testEngine(t, "builtin.keywords", `{"words":["forbidden"]}`, guardrailpolicy.OutputStream, tc.action, tc.monitor, nil)
			stream, err := NewStream(engine, Evaluation{}, 1024)
			if err != nil {
				t.Fatal(err)
			}
			out, err := stream.PushSegments(t.Context(), []byte("reasoning"), []Delta{{ID: "reasoning", Text: "forbidden", Group: "candidate"}})
			if err != nil || len(out) != 0 {
				t.Fatalf("first push out=%q err=%v", out, err)
			}
			out, err = stream.PushSegments(t.Context(), []byte("answer"), []Delta{{ID: "answer", Text: "answer", Group: "candidate"}})
			if err != nil {
				t.Fatal(err)
			}
			if len(out) != 1 || string(out[0]) != "reasoning" {
				t.Fatalf("non-enforcing keyword pinned the paused reasoning frame: %q", out)
			}
			out, err = stream.Finish(t.Context())
			if err != nil || len(out) != 1 || string(out[0]) != "answer" {
				t.Fatalf("finish out=%q err=%v", out, err)
			}
		})
	}
}
