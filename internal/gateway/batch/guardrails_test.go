package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

func compileKeywordEngine(t *testing.T, phase guardrail.Phase, action guardrail.Action, monitor bool, words ...string) *guardrails.Engine {
	t.Helper()
	cfg, err := json.Marshal(map[string]any{"words": words})
	if err != nil {
		t.Fatal(err)
	}
	rev := guardrails.Revision{
		ID:            "rev-1",
		GuardrailID:   "check-keywords",
		ProjectID:     "proj-1",
		Type:          "builtin.keywords",
		Configuration: cfg,
		TimeoutMS:     1000,
		OnError:       guardrail.FailClosed,
	}
	engine, err := guardrails.Compile([]guardrails.Entry{
		{
			GuardrailID: rev.GuardrailID,
			RevisionID:  rev.ID,
			Phase:       phase,
			Action:      action,
			Monitor:     monitor,
		},
	}, map[string]guardrails.Revision{rev.ID: rev})
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestScanJSONLInputActions(t *testing.T) {
	input := strings.Join([]string{
		`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello world"}]}}`,
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"my secret token"}]}}`,
		`{"custom_id":"req-3","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"safe request"}]}}`,
	}, "\n") + "\n"

	t.Run("block_batch rejects on violating line", func(t *testing.T) {
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Block, false, "secret")
		var out bytes.Buffer
		summary, err := ScanJSONLInput(context.Background(), strings.NewReader(input), &out, engine, ScanOptions{
			Route:  "test-route",
			Action: GuardrailActionBlockBatch,
		})
		if !errors.Is(err, guardrails.ErrBlocked) {
			t.Fatalf("err = %v, want guardrails.ErrBlocked", err)
		}
		if summary.ScannedLines != 2 || summary.FlaggedLines != 1 || summary.BlockedLines != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if len(summary.SampleTriggers) != 1 || summary.SampleTriggers[0].CustomID != "req-2" {
			t.Fatalf("unexpected triggers: %+v", summary.SampleTriggers)
		}
		// Ensure raw payload text is never leaked into triggers.
		rawSummary, _ := json.Marshal(summary)
		if strings.Contains(string(rawSummary), "my secret token") {
			t.Fatalf("summary leaked raw prompt text: %s", rawSummary)
		}
	})

	t.Run("drop_line omits violating line and preserves safe lines", func(t *testing.T) {
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Block, false, "secret")
		var out bytes.Buffer
		summary, err := ScanJSONLInput(context.Background(), strings.NewReader(input), &out, engine, ScanOptions{
			Route:  "test-route",
			Action: GuardrailActionDropLine,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.ScannedLines != 3 || summary.FlaggedLines != 1 || summary.DroppedLines != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d output lines, want 2: %s", len(lines), out.String())
		}
		if strings.Contains(out.String(), "req-2") {
			t.Fatalf("expected req-2 to be dropped: %s", out.String())
		}
	})

	t.Run("redact_line rewrites violating text in place", func(t *testing.T) {
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Redact, false, "secret")
		var out bytes.Buffer
		summary, err := ScanJSONLInput(context.Background(), strings.NewReader(input), &out, engine, ScanOptions{
			Route:  "test-route",
			Action: GuardrailActionRedactLine,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.ScannedLines != 3 || summary.FlaggedLines != 1 || summary.RedactedLines != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if strings.Contains(out.String(), "secret") {
			t.Fatalf("expected secret to be redacted: %s", out.String())
		}
		if !strings.Contains(out.String(), "req-2") {
			t.Fatalf("expected req-2 to remain in output: %s", out.String())
		}
	})

	t.Run("monitor records violation without mutating lines", func(t *testing.T) {
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Block, true, "secret")
		var out bytes.Buffer
		summary, err := ScanJSONLInput(context.Background(), strings.NewReader(input), &out, engine, ScanOptions{
			Route:  "test-route",
			Action: GuardrailActionMonitor,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.ScannedLines != 3 || summary.FlaggedLines != 1 || summary.BlockedLines != 0 || summary.DroppedLines != 0 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 3 {
			t.Fatalf("got %d output lines, want 3", len(lines))
		}
	})
}

func TestScanJSONLOutputRedactsAndBlocks(t *testing.T) {
	output := strings.Join([]string{
		`{"id":"batch_req_1","custom_id":"req-1","response":{"status_code":200,"body":{"choices":[{"message":{"role":"assistant","content":"all clear"}}]}}}`,
		`{"id":"batch_req_2","custom_id":"req-2","response":{"status_code":200,"body":{"choices":[{"message":{"role":"assistant","content":"leaked secret value"}}]}}}`,
	}, "\n") + "\n"

	engine := compileKeywordEngine(t, guardrail.Output, guardrail.Redact, false, "secret")
	var out bytes.Buffer
	summary, err := ScanJSONLOutput(context.Background(), strings.NewReader(output), &out, engine, ScanOptions{
		Route:  "test-route",
		Action: GuardrailActionRedactLine,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if summary.ScannedLines != 2 || summary.FlaggedLines != 1 || summary.RedactedLines != 1 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if strings.Contains(out.String(), "secret") {
		t.Fatalf("expected output secret to be redacted: %s", out.String())
	}
}

func TestScanJSONLEnforcesLineSizeBound(t *testing.T) {
	huge := strings.Repeat("a", batches.MaxLineBytes+64) + "\n"
	_, err := ScanJSONLInput(context.Background(), strings.NewReader(huge), nil, nil, ScanOptions{})
	if !errors.Is(err, batches.ErrLineTooLarge) {
		t.Fatalf("err = %v, want batches.ErrLineTooLarge", err)
	}
}

func TestGuardrailActionWeakerThan(t *testing.T) {
	t.Parallel()

	ordered := []GuardrailAction{
		GuardrailActionMonitor,
		GuardrailActionRedactLine,
		GuardrailActionDropLine,
		GuardrailActionBlockBatch,
	}
	for i, candidate := range ordered {
		for j, floor := range ordered {
			want := i < j
			if got := candidate.WeakerThan(floor); got != want {
				t.Errorf("%q.WeakerThan(%q) = %v, want %v", candidate, floor, got, want)
			}
		}
		if !GuardrailAction("unknown").WeakerThan(candidate) {
			t.Errorf("unknown action should be weaker than %q", candidate)
		}
	}
}

func TestScanJSONLLazyRewrite(t *testing.T) {
	t.Parallel()
	const clean = `{"body":{"prompt":"hello"}}`
	const bad = `{"body":{"prompt":"secret"}}`
	const prefix = " \r\n  " + clean + "  \r\n"
	engine := compileKeywordEngine(t, guardrail.Input, guardrail.Redact, false, "secret")
	for _, tc := range []struct {
		action  GuardrailAction
		input   string
		rewrite bool
	}{
		{GuardrailActionMonitor, prefix + bad, false},
		{GuardrailActionBlockBatch, prefix, false},
		{GuardrailActionDropLine, prefix, false},
		{GuardrailActionRedactLine, prefix, false},
		{GuardrailActionDropLine, prefix + bad + "\n" + clean, true},
		{GuardrailActionRedactLine, prefix + bad + "\n" + clean, true},
	} {
		calls := 0
		var suffix bytes.Buffer
		summary, err := ScanJSONLInput(t.Context(), strings.NewReader(tc.input), nil, engine, ScanOptions{
			Action: tc.action,
			StartRewrite: func(n int64) io.Writer {
				calls++
				if n != int64(len(prefix)) {
					t.Fatalf("prefix = %d, want %d", n, len(prefix))
				}
				return &suffix
			},
		})
		if err != nil || (calls == 1) != tc.rewrite || calls > 1 {
			t.Fatalf("calls=%d summary=%+v err=%v", calls, summary, err)
		}
		if tc.rewrite && (strings.Contains(suffix.String(), "secret") || !strings.HasSuffix(suffix.String(), clean+"\n")) {
			t.Fatalf("bad suffix %q", suffix.String())
		}
	}
}

func TestScanDocument(t *testing.T) {
	t.Parallel()
	parse := func(line string) oif.Document {
		t.Helper()
		doc, err := oif.ParseJSON([]byte(line), oif.Limits{AllowDuplicateKeys: true, MaxBytes: batches.MaxLineBytes})
		if err != nil {
			t.Fatalf("ParseJSON failed: %v", err)
		}
		return doc
	}
	cleanDoc := parse(`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello world"}]}}`)
	badDoc := parse(`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"my secret token"}]}}`)

	t.Run("clean document passes unchanged", func(t *testing.T) {
		t.Parallel()
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Redact, false, "secret")
		var summary GuardrailSummary
		res, err := ScanDocument(t.Context(), cleanDoc, 1, engine, guardrail.Input, GuardrailActionRedactLine, ScanOptions{Route: "r"}, &summary)
		if err != nil || res.Changed || res.Dropped || res.Blocked {
			t.Fatalf("unexpected result: %+v err=%v", res, err)
		}
		if !bytes.Equal(res.Document.Bytes(), cleanDoc.Bytes()) {
			t.Fatalf("expected original document bytes")
		}
	})

	t.Run("redact_line returns rewritten oif.Document with Changed=true", func(t *testing.T) {
		t.Parallel()
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Redact, false, "secret")
		var summary GuardrailSummary
		res, err := ScanDocument(t.Context(), badDoc, 2, engine, guardrail.Input, GuardrailActionRedactLine, ScanOptions{Route: "r"}, &summary)
		if err != nil || !res.Changed || res.Dropped || res.Blocked {
			t.Fatalf("unexpected result: %+v err=%v", res, err)
		}
		if strings.Contains(string(res.Document.Bytes()), "secret") {
			t.Fatalf("expected secret to be redacted: %s", res.Document.Bytes())
		}
		if summary.RedactedLines != 1 || summary.FlaggedLines != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
	})

	t.Run("drop_line returns Dropped=true", func(t *testing.T) {
		t.Parallel()
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Block, false, "secret")
		var summary GuardrailSummary
		res, err := ScanDocument(t.Context(), badDoc, 2, engine, guardrail.Input, GuardrailActionDropLine, ScanOptions{Route: "r"}, &summary)
		if err != nil || !res.Dropped || res.Blocked || res.Changed {
			t.Fatalf("unexpected result: %+v err=%v", res, err)
		}
		if summary.DroppedLines != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
	})

	t.Run("block_batch returns Blocked=true", func(t *testing.T) {
		t.Parallel()
		engine := compileKeywordEngine(t, guardrail.Input, guardrail.Block, false, "secret")
		var summary GuardrailSummary
		res, err := ScanDocument(t.Context(), badDoc, 2, engine, guardrail.Input, GuardrailActionBlockBatch, ScanOptions{Route: "r"}, &summary)
		if err != nil || !res.Blocked || res.Dropped || res.Changed {
			t.Fatalf("unexpected result: %+v err=%v", res, err)
		}
		if summary.BlockedLines != 1 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
	})

	t.Run("IsGuardrailParseLimitError classifies depth and node limits", func(t *testing.T) {
		t.Parallel()
		if !IsGuardrailParseLimitError(&oif.SourceError{Code: "depth_limit"}) {
			t.Error("expected depth_limit to be recognized")
		}
		if !IsGuardrailParseLimitError(&oif.SourceError{Code: "node_limit"}) {
			t.Error("expected node_limit to be recognized")
		}
		if IsGuardrailParseLimitError(&oif.SourceError{Code: "expected_object"}) {
			t.Error("did not expect expected_object to be treated as limit error")
		}
	})
}
