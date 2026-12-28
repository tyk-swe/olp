package guardrails

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestRegexRuleIdentifiersAreBounded(t *testing.T) {
	for _, tc := range []struct {
		id    string
		valid bool
	}{
		{"rule", true},
		{"Rule_1-example", true},
		{strings.Repeat("a", 64), true},
		{strings.Repeat("a", 65), false},
		{"", false},
		{"1rule", false},
		{"rule.name", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			_, err := compilePatterns([]Pattern{{ID: tc.id, Pattern: "sample"}}, "sample", "")
			if (err == nil) != tc.valid {
				t.Errorf("id %q valid=%t, error=%v", tc.id, tc.valid, err)
			}
		})
	}
}

func TestRegexRuleSizesAreBounded(t *testing.T) {
	for _, tc := range []struct {
		name         string
		patternBytes int
		replacement  string
		valid        bool
	}{
		{name: "total at limit", patternBytes: maxTotalPatternBytes, valid: true},
		{name: "total above limit", patternBytes: maxTotalPatternBytes + 1},
		{name: "replacement at limit", patternBytes: 1, replacement: strings.Repeat("é", maxReplacementChars), valid: true},
		{name: "replacement above limit", patternBytes: 1, replacement: strings.Repeat("é", maxReplacementChars+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Repeat("a", tc.patternBytes)
			count := (len(text) + maxPatternBytes - 1) / maxPatternBytes
			patterns := slices.Collect(func(yield func(Pattern) bool) {
				for i := range count {
					start := i * maxPatternBytes
					pattern := text[start:min(start+maxPatternBytes, len(text))]
					if !yield(Pattern{ID: fmt.Sprintf("rule%d", i), Pattern: pattern, Replacement: &tc.replacement}) {
						return
					}
				}
			})
			config, err := json.Marshal(regexConfig{Rules: patterns})
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseRevision(Revision{Type: "builtin.regex", Configuration: config, TimeoutMS: 1, OnError: guardrail.FailClosed})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t, error=%v", tc.valid, err)
			}
		})
	}
}

func TestTypeSafeWorkflowPolicies(t *testing.T) {
	for _, tc := range []struct {
		name, configuration string
		valid               bool
	}{
		{"route", `{"route":"relevance-route"}`, true},
		{"missing route", `{}`, false},
		{"invalid route", `{"route":"bad route"}`, false},
		{"unknown field", `{"route":"relevance-route","extra":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition := Revision{Type: "typesafe", Configuration: json.RawMessage(tc.configuration), TimeoutMS: 1000, OnError: guardrail.FailClosed}
			if _, err := ParseRevision(definition); (err == nil) != tc.valid {
				t.Fatalf("valid=%t, error=%v", tc.valid, err)
			}
		})
	}

	definitions := map[string]Revision{
		"active":  {ID: "active", GuardrailID: "active", Type: "typesafe", Configuration: json.RawMessage(`{"route":"relevance-route"}`), TimeoutMS: 1000, OnError: guardrail.FailOpen},
		"monitor": {ID: "monitor", GuardrailID: "monitor", Type: "typesafe", Configuration: json.RawMessage(`{"route":"monitor-route"}`), TimeoutMS: 1000, OnError: guardrail.FailClosed},
		"output":  {ID: "output", GuardrailID: "output", Type: "typesafe", Configuration: json.RawMessage(`{"route":"output-route"}`), TimeoutMS: 1000, OnError: guardrail.FailClosed},
		"keyword": {ID: "keyword", GuardrailID: "keyword", Type: "builtin.keywords", Configuration: json.RawMessage(`{"words":["secret"]}`), TimeoutMS: 1000, OnError: guardrail.FailClosed},
	}
	entries := []Entry{
		{GuardrailID: "active", RevisionID: "active", Phase: guardrail.Input, Action: guardrail.Block},
		{GuardrailID: "monitor", RevisionID: "monitor", Phase: guardrail.Input, Action: guardrail.Block, Monitor: true},
		{GuardrailID: "output", RevisionID: "output", Phase: guardrail.Output, Action: guardrail.Block},
		{GuardrailID: "keyword", RevisionID: "keyword", Phase: guardrail.Input, Action: guardrail.Block},
	}
	engine, err := Compile(entries, definitions)
	if err != nil {
		t.Fatal(err)
	}
	policies := engine.TypeSafePolicies()
	if len(policies) != 1 || policies[0].Config.Route != "relevance-route" || policies[0].Entry.RevisionID != "active" || policies[0].Revision.OnError != guardrail.FailOpen {
		t.Fatalf("unexpected effective policies: %+v", policies)
	}
	if engine.OnlyTypeSafe() || engine.WithoutModelGuardrails() == nil {
		t.Fatal("mixed policy lost its local guardrail")
	}
	if _, err := evaluateText(t, engine.WithoutModelGuardrails(), "secret", guardrail.Input, nil); !errors.Is(err, ErrBlocked) {
		t.Fatalf("local input policy did not remain effective: %v", err)
	}
	only := testEngine(t, "typesafe", `{"route":"relevance-route"}`, guardrail.Input, guardrail.Block, false, nil)
	if !only.OnlyTypeSafe() || only.WithoutModelGuardrails() != nil {
		t.Fatal("TypeSafe was not isolated from recursive model evaluations")
	}
	result, err := only.Evaluate(t.Context(), Evaluation{Phase: guardrail.Input, Segments: []Segment{{ID: "user", Text: "request"}}, InternalModel: true}, nil)
	if err != nil || len(result.Decisions) != 1 || result.Decisions[0].Outcome != "skipped" {
		t.Fatalf("internal model unexpectedly evaluated TypeSafe: %+v, %v", result, err)
	}
}

func TestCompressionSkipsExemptContent(t *testing.T) {
	config := `{"endpoint":"https://guardrail.example/scan","credential_ref":"credential","content_egress":true}`
	evaluator := EvaluatorFunc(func(context.Context, Revision, Spec, Evaluation) (Verdict, error) {
		t.Error("exempt content was sent for compression")
		return Verdict{}, nil
	})
	engine := testEngine(t, "headroom", config, guardrail.Input, guardrail.Redact, false, evaluator)
	result, err := engine.Evaluate(t.Context(), Evaluation{
		Phase: guardrail.Input, Segments: []Segment{{ID: "recovered", Text: "original"}},
		CompressionExemptIDs: []string{"recovered"}, WorkflowRecovery: true,
	}, nil)
	if err != nil || result.Changed || len(result.Recovery) != 0 || len(result.Segments) != 1 || result.Segments[0].Text != "original" || len(result.Decisions) != 1 || result.Decisions[0].Outcome != "skipped" {
		t.Fatalf("exempt content was changed: %+v, %v", result, err)
	}
	if testEngine(t, "headroom", config, guardrail.Input, guardrail.Redact, true, evaluator).HasCompression() {
		t.Fatal("monitoring compression should not enable recovery")
	}
}

func TestNativeToolResultsKeepRecoveryIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, document, pointer, contentPointer, idPointer, callID string
	}{
		{"chat", `{"messages":[{"role":"tool","tool_call_id":"chat-call","content":"original"}]}`, "/messages/0", "/messages/0/content", "/messages/0/tool_call_id", "chat-call"},
		{"responses", `{"input":[{"type":"function_call_output","call_id":"responses-call","output":"original"}]}`, "/input/0", "/input/0/output", "/input/0/call_id", "responses-call"},
		{"anthropic", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"anthropic-call","content":[{"type":"text","text":"original"}]}]}]}`, "/messages/0/content/0", "/messages/0/content/0/content/0/text", "/messages/0/content/0/tool_use_id", "anthropic-call"},
		{"gemini", `{"contents":[{"role":"user","parts":[{"functionResponse":{"id":"gemini-call","name":"read","response":{"nested":{"text":"original"}}},"thoughtSignature":"signed"}]}]}`, "/contents/0/parts/0", "/contents/0/parts/0/functionResponse/response/nested/text", "/contents/0/parts/0/functionResponse/id", "gemini-call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := oif.ParseJSON([]byte(tc.document), oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			surface, err := NativeSurface(document, false)
			if err != nil || len(surface.Segments) != 1 || surface.Segments[0].Kind != "tool_result" || surface.Segments[0].ToolCallID != tc.callID || !slices.Equal(surface.TextAt(tc.pointer), []string{"original"}) {
				t.Fatalf("tool result could not be identified: %+v, %v", surface, err)
			}
			changed := []Segment{{ID: surface.Segments[0].ID, Text: surface.Replacement(0, "[protected]")}}
			updated, err := surface.Apply(changed)
			if err != nil {
				t.Fatal(err)
			}
			content, found := updated.Lookup(tc.contentPointer)
			text, isText := content.Text()
			id, foundID := updated.Lookup(tc.idPointer)
			idText, isID := id.Text()
			if !found || !isText || text != "[protected]" || !foundID || !isID || idText != tc.callID || document.Raw() != tc.document {
				t.Fatalf("transformation lost content identity: %s", updated.Raw())
			}
		})
	}
}

func testEngine(t testing.TB, kind Kind, config string, phase guardrail.Phase, action guardrail.Action, monitor bool, external Evaluator) *Engine {
	t.Helper()
	d := Revision{ID: "revision", GuardrailID: "guard", ProjectID: "project", Type: kind, Configuration: json.RawMessage(config), TimeoutMS: 1000, OnError: guardrail.FailClosed}
	e, err := compileBound([]Entry{{GuardrailID: d.GuardrailID, RevisionID: d.ID, Phase: phase, Action: action, Monitor: monitor}}, map[string]Revision{d.ID: d}, external)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func compileBound(entries []Entry, definitions map[string]Revision, external Evaluator) (*Engine, error) {
	engine, err := Compile(entries, definitions)
	if err != nil {
		return nil, err
	}
	return engine.Bind(external), nil
}
func evaluateText(t testing.TB, e *Engine, text string, phase guardrail.Phase, m *Masking) (Result, error) {
	t.Helper()
	return e.Evaluate(context.Background(), Evaluation{Phase: phase, Segments: []Segment{{ID: "text", Text: text}}}, m)
}

func TestDetectorCorpus(t *testing.T) {
	cases := []struct{ kind, category, positive, negative string }{
		{"builtin.pii", "pii.email", "メール alice@example.com", "alice at example dot com"},
		{"builtin.pii", "pii.phone", "+44 20 7946 0958", "12345"},
		{"builtin.pii", "pii.payment_card", "4111 1111 1111 1111", "4111 1111 1111 1112"},
		{"builtin.pii", "pii.iban", "GB82 WEST 1234 5698 7654 32 EXTRA", "GB83 WEST 1234 5698 7654 32"},
		{"builtin.pii", "pii.us_ssn", "123-45-6789", "000-45-6789"},
		{"builtin.pii", "pii.ip_address", "2001:db8::1", "999.999.999.999"},
		{"builtin.secrets", "secret.private_key", "-----BEGIN PRIVATE KEY-----\nABC\n-----END PRIVATE KEY-----", "-----BEGIN PUBLIC KEY-----ABC-----END PUBLIC KEY-----"},
		{"builtin.secrets", "secret.jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl", "eyJbroken.notjson.signature"},
		{"builtin.secrets", "secret.aws_access_key", "AKIAIOSFODNN7EXAMPLE", "AKIAshort"},
		{"builtin.secrets", "secret.google_cloud", "AIza" + strings.Repeat("a", 35), "AIza123"},
		{"builtin.secrets", "secret.azure", "AccountKey=" + strings.Repeat("a", 86) + "==", "AccountKey=abc"},
		{"builtin.secrets", "secret.github", githubFixture(strings.Repeat("a", 30)), "ghp_short"},
		{"builtin.secrets", "secret.gitlab", "glpat-" + strings.Repeat("x", 20), "glpat-short"},
		{"builtin.secrets", "secret.slack", "xoxb-" + strings.Repeat("x", 30), "xoxb-short"},
		{"builtin.secrets", "secret.stripe", "sk_live_" + strings.Repeat("a", 24), "pk_live_public"},
		{"builtin.secrets", "secret.openai", "sk-proj-" + strings.Repeat("a", 40), "sk-short"},
		{"builtin.secrets", "secret.anthropic", "sk-ant-api03-" + strings.Repeat("a", 40), "sk-ant-short"},
	}
	for _, tc := range cases {
		t.Run(tc.category, func(t *testing.T) {
			config, _ := json.Marshal(entityConfig{Categories: []string{tc.category}})
			e := testEngine(t, Kind(tc.kind), string(config), guardrail.Input, guardrail.Block, false, nil)
			positive, err := evaluateText(t, e, tc.positive, guardrail.Input, nil)
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("missed positive: %s %+v", tc.category, positive)
			}
			negative, err := evaluateText(t, e, tc.negative, guardrail.Input, nil)
			if err != nil {
				t.Fatalf("false positive: %s %+v", tc.category, negative)
			}
		})
	}
}

func TestRedactAdjacentPaymentDetails(t *testing.T) {
	t.Parallel()
	e := testEngine(t, "builtin.pii", `{"categories":["pii.payment_card","pii.iban"]}`, guardrail.Input, guardrail.Redact, false, nil)
	for _, tc := range []struct{ input, want string }{
		{"Line 2 4111 1111 1111 1111", "Line 2 [REDACTED]"},
		{"Room 12 4111-1111-1111-1111", "Room 12 [REDACTED]"},
		{"Cards 5555 5555 5555 4444 4111 1111 1111 1111", "Cards [REDACTED] [REDACTED]"},
		{"Accounts GB82 WEST 1234 5698 7654 32 DE89 3704 0044 0532 0130 00", "Accounts [REDACTED] [REDACTED]"},
	} {
		result, err := evaluateText(t, e, tc.input, guardrail.Input, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := result.Segments[0].Text; got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestSchemaDoesNotFetchRemoteReferences(t *testing.T) {
	d := Revision{Type: "builtin.schema", Configuration: json.RawMessage(`{"schema":{"$ref":"https://127.0.0.1/private"}}`), TimeoutMS: 100, OnError: guardrail.FailClosed}
	if _, err := ParseRevision(d); err == nil {
		t.Fatal("accepted remote schema")
	}
	e := testEngine(t, "builtin.schema", `{"schema":{"type":"object","required":["ok"],"properties":{"ok":{"const":true}},"additionalProperties":false}}`, guardrail.Output, guardrail.Block, false, nil)
	if _, err := evaluateText(t, e, `{"ok":true}`, guardrail.Output, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := evaluateText(t, e, `{"ok":false}`, guardrail.Output, nil); !errors.Is(err, ErrBlocked) {
		t.Fatal(err)
	}
}
func BenchmarkBuiltins100KTokens(b *testing.B) {
	e := testEngine(b, "builtin.pii", `{}`, guardrail.Input, guardrail.Block, false, nil)
	text := strings.Repeat("ordinary safe prompt words ", 20000)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		_, _ = evaluateText(b, e, text, guardrail.Input, nil)
	}
}
func BenchmarkUnconfigured(b *testing.B) {
	var e *Engine
	request := Evaluation{Phase: guardrail.Input}
	b.ReportAllocs()
	for b.Loop() {
		_, _ = e.Evaluate(context.Background(), request, nil)
	}
}

func githubFixture(entropy string) string {
	alphabet := "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	n := crc32.ChecksumIEEE([]byte(entropy))
	checksum := []byte("000000")
	for i := 5; i >= 0; i-- {
		checksum[i] = alphabet[n%62]
		n /= 62
	}
	return "ghp_" + entropy + string(checksum)
}

func TestScanPIIHintsBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text           string
		wantDigitColon bool
		wantAt         bool
	}{
		{"ordinary safe text without hints", false, false},
		{"slashes / and semicolons ; and utf café", false, false},
		{"prefix0suffix", true, false},
		{"prefix9suffix", true, false},
		{"prefix:suffix", true, false},
		{"prefix@suffix", false, true},
		{"prefix@suffix and 7 tail", true, true},
		{"prefix7suffix and @ tail", true, true},
		{"1234567890123456@", true, true},
		{"abcdefghijklmno@", false, true},
		{"abcdefghijklmno0", true, false},
		{"abcdefghijklmno:", true, false},
	} {
		gotDC, gotAt := scanPIIHints(tc.text)
		if gotDC != tc.wantDigitColon || gotAt != tc.wantAt {
			t.Errorf("scanPIIHints(%q) = (%v, %v), want (%v, %v)", tc.text, gotDC, gotAt, tc.wantDigitColon, tc.wantAt)
		}
	}
	for b := range 256 {
		wantDC := b >= '0' && b <= ':'
		wantAt := b == '@'
		for pos := range 8 {
			var buf [16]byte
			for i := range buf {
				buf[i] = 'a'
			}
			buf[pos] = byte(b)
			gotDC, gotAt := scanPIIHints(string(buf[:]))
			if gotDC != wantDC || gotAt != wantAt {
				t.Fatalf("byte 0x%02x at pos %d: got (%v, %v), want (%v, %v)", b, pos, gotDC, gotAt, wantDC, wantAt)
			}
		}
	}
}

func TestKeywordsASCIIToUnicodeTransition(t *testing.T) {
	t.Parallel()
	e := testEngine(t, "builtin.keywords", `{"words":["café","straße","secret"]}`, guardrail.Input, guardrail.Redact, false, nil)
	res, err := evaluateText(t, e, "ordinary ascii prefix then STRASSE and CAFÉ and secret", guardrail.Input, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "ordinary ascii prefix then [REDACTED] and [REDACTED] and [REDACTED]"
	if len(res.Segments) != 1 || res.Segments[0].Text != want {
		t.Fatalf("got %q, want %q", res.Segments[0].Text, want)
	}
}

func BenchmarkGuardrailStreaming(b *testing.B) {
	engine := testEngine(b, "builtin.keywords", `{"words":["forbidden"]}`, guardrail.OutputStream, guardrail.Block, false, nil)
	frame := []byte(strings.Repeat("ordinary safe text ", 256))
	text := string(frame)
	b.ReportAllocs()
	b.SetBytes(int64(len(frame) * 100))
	for b.Loop() {
		stream, err := NewStream(engine, Evaluation{}, DefaultWindowBytes)
		if err != nil {
			b.Fatal(err)
		}
		for range 100 {
			if _, err = stream.PushSegments(b.Context(), frame, []Delta{{ID: "stream", Text: text}}); err != nil {
				b.Fatal(err)
			}
		}
		if _, err = stream.Finish(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
}

type funcDetector struct {
	w  int
	fn func(context.Context, Evaluation) (Verdict, error)
}

func (d funcDetector) width() int { return d.w }
func (d funcDetector) detect(ctx context.Context, e Evaluation) (Verdict, error) {
	return d.fn(ctx, e)
}

func TestSyncDetectorRespectsParentCancelAndTimeoutWithoutTimer(t *testing.T) {
	t.Run("parent cancellation", func(t *testing.T) {
		for _, tc := range []struct {
			onError guardrail.OnError
			wantErr error
			outcome guardrail.Outcome
		}{
			{guardrail.FailClosed, ErrBlocked, guardrail.FailedClosed},
			{guardrail.FailOpen, nil, guardrail.FailedOpen},
		} {
			var seenErr error
			var seenDone <-chan struct{}
			engine := &Engine{entries: []compiledEntry{{
				entry:      Entry{GuardrailID: "sync", RevisionID: "rev", Phase: guardrail.OutputStream, Action: guardrail.Block},
				definition: Revision{ID: "rev", GuardrailID: "sync", TimeoutMS: 5000, OnError: tc.onError},
				detector: funcDetector{w: 8, fn: func(ctx context.Context, _ Evaluation) (Verdict, error) {
					seenDone = ctx.Done()
					seenErr = ctx.Err()
					return Verdict{}, seenErr
				}},
			}}}
			parent, cancel := context.WithCancel(t.Context())
			cancel()
			res, err := engine.Evaluate(parent, Evaluation{Phase: guardrail.OutputStream, Segments: []Segment{{ID: "s", Text: "hello"}}}, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("onError=%s: err=%v, want %v", tc.onError, err, tc.wantErr)
			}
			if !errors.Is(seenErr, context.Canceled) {
				t.Fatalf("detector saw err=%v, want context.Canceled", seenErr)
			}
			if seenDone != parent.Done() {
				t.Fatal("sync detector did not reuse parent Done channel")
			}
			if len(res.Decisions) != 1 || res.Decisions[0].Outcome != tc.outcome {
				t.Fatalf("decisions=%+v, want outcome %s", res.Decisions, tc.outcome)
			}
		}
	})

	t.Run("timeout expiry without timer allocation", func(t *testing.T) {
		for _, tc := range []struct {
			onError guardrail.OnError
			wantErr error
			outcome guardrail.Outcome
		}{
			{guardrail.FailClosed, ErrBlocked, guardrail.FailedClosed},
			{guardrail.FailOpen, nil, guardrail.FailedOpen},
		} {
			var seenErr error
			var seenDone <-chan struct{}
			var hasDeadline bool
			engine := &Engine{entries: []compiledEntry{{
				entry:      Entry{GuardrailID: "sync", RevisionID: "rev", Phase: guardrail.OutputStream, Action: guardrail.Block},
				definition: Revision{ID: "rev", GuardrailID: "sync", TimeoutMS: 10, OnError: tc.onError},
				detector: funcDetector{w: 8, fn: func(ctx context.Context, _ Evaluation) (Verdict, error) {
					seenDone = ctx.Done()
					_, hasDeadline = ctx.Deadline()
					limit := time.Now().Add(200 * time.Millisecond)
					for time.Now().Before(limit) {
						if err := ctx.Err(); err != nil {
							seenErr = err
							return Verdict{}, err
						}
						time.Sleep(time.Millisecond)
					}
					return Verdict{}, nil
				}},
			}}}
			res, err := engine.Evaluate(context.Background(), Evaluation{Phase: guardrail.OutputStream, Segments: []Segment{{ID: "s", Text: "hello"}}}, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("onError=%s: err=%v, want %v", tc.onError, err, tc.wantErr)
			}
			if !hasDeadline {
				t.Fatal("sync deadline context did not report a deadline")
			}
			if seenDone != nil {
				t.Fatal("sync detector allocated a Done channel when parent had none")
			}
			if !errors.Is(seenErr, context.DeadlineExceeded) {
				t.Fatalf("detector saw err=%v, want context.DeadlineExceeded", seenErr)
			}
			if len(res.Decisions) != 1 || res.Decisions[0].Outcome != tc.outcome {
				t.Fatalf("decisions=%+v, want outcome %s", res.Decisions, tc.outcome)
			}
		}
	})

	t.Run("earlier parent deadline wins", func(t *testing.T) {
		parent, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		parentDeadline, _ := parent.Deadline()
		var gotDeadline time.Time
		engine := &Engine{entries: []compiledEntry{{
			entry:      Entry{GuardrailID: "sync", RevisionID: "rev", Phase: guardrail.OutputStream, Action: guardrail.Block},
			definition: Revision{ID: "rev", GuardrailID: "sync", TimeoutMS: 5000, OnError: guardrail.FailClosed},
			detector: funcDetector{w: 8, fn: func(ctx context.Context, _ Evaluation) (Verdict, error) {
				gotDeadline, _ = ctx.Deadline()
				return Verdict{}, nil
			}},
		}}}
		if _, err := engine.Evaluate(parent, Evaluation{Phase: guardrail.OutputStream, Segments: []Segment{{ID: "s", Text: "hello"}}}, nil); err != nil {
			t.Fatal(err)
		}
		if !gotDeadline.Equal(parentDeadline) {
			t.Fatalf("deadline=%v, want earlier parent deadline %v", gotDeadline, parentDeadline)
		}
	})
}

func TestExternalDetectorUsesRealTimeoutContext(t *testing.T) {
	var doneClosed bool
	evaluator := EvaluatorFunc(func(ctx context.Context, _ Revision, _ Spec, _ Evaluation) (Verdict, error) {
		if ctx.Done() == nil {
			t.Error("external detector received nil Done channel")
			return Verdict{}, ErrEvaluation
		}
		select {
		case <-ctx.Done():
			doneClosed = true
			return Verdict{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
			return Verdict{}, nil
		}
	})
	d := Revision{
		ID: "ext-rev", GuardrailID: "ext", ProjectID: "project", Type: "webhook",
		Configuration: json.RawMessage(`{"endpoint":"https://guardrail.example/scan","credential_ref":"credential","content_egress":true}`),
		TimeoutMS:     10, OnError: guardrail.FailClosed,
	}
	engine, err := compileBound([]Entry{{GuardrailID: d.GuardrailID, RevisionID: d.ID, Phase: guardrail.Input, Action: guardrail.Block}}, map[string]Revision{d.ID: d}, evaluator)
	if err != nil {
		t.Fatal(err)
	}
	res, err := engine.Evaluate(context.Background(), Evaluation{Phase: guardrail.Input, Segments: []Segment{{ID: "s", Text: "hello"}}}, nil)
	if !errors.Is(err, ErrBlocked) || !doneClosed || len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedClosed {
		t.Fatalf("external timeout did not cancel via Done(): doneClosed=%v err=%v res=%+v", doneClosed, err, res)
	}
}

func multiKeywordStreamEngine(tb testing.TB, count int) *Engine {
	tb.Helper()
	entries := make([]Entry, count)
	defs := make(map[string]Revision, count)
	for i := range count {
		id := fmt.Sprintf("guard%d", i)
		revID := fmt.Sprintf("rev%d", i)
		cfg := fmt.Sprintf(`{"words":["forbidden%d"]}`, i)
		defs[revID] = Revision{
			ID: revID, GuardrailID: id, ProjectID: "project",
			Type: "builtin.keywords", Configuration: json.RawMessage(cfg),
			TimeoutMS: 1000, OnError: guardrail.FailClosed,
		}
		entries[i] = Entry{GuardrailID: id, RevisionID: revID, Phase: guardrail.OutputStream, Action: guardrail.Block}
	}
	engine, err := Compile(entries, defs)
	if err != nil {
		tb.Fatal(err)
	}
	return engine
}

func TestStreamMultiGuardrailLinearScalingAndDefensiveDecisions(t *testing.T) {
	frame := []byte(strings.Repeat("ordinary safe text ", 64))
	text := string(frame)
	deltas := []Delta{{ID: "stream", Text: text}}

	measure := func(count int) (float64, []guardrail.Evidence) {
		engine := multiKeywordStreamEngine(t, count)
		var lastDecisions []guardrail.Evidence
		allocs := testing.AllocsPerRun(5, func() {
			stream, err := NewStream(engine, Evaluation{}, DefaultWindowBytes)
			if err != nil {
				t.Fatal(err)
			}
			for range 50 {
				if _, err := stream.PushSegments(context.Background(), frame, deltas); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := stream.Finish(context.Background()); err != nil {
				t.Fatal(err)
			}
			lastDecisions = stream.Decisions()
		})
		return allocs, lastDecisions
	}

	allocs1, dec1 := measure(1)
	allocs8, dec8 := measure(8)
	allocs32, dec32 := measure(32)

	if len(dec1) != 1 || len(dec8) != 8 || len(dec32) != 32 {
		t.Fatalf("unexpected folded decision counts: %d, %d, %d", len(dec1), len(dec8), len(dec32))
	}
	if err := guardrail.ValidateEvidence(dec32); err != nil {
		t.Fatalf("multi-guardrail decisions violated evidence bounds: %v", err)
	}
	// Per-guardrail marginal allocations must remain bounded linearly, not O(D^2).
	// Compare marginal allocs per guardrail between D=8 and D=32.
	marginal8 := (allocs8 - allocs1) / 7
	marginal32 := (allocs32 - allocs1) / 31
	if marginal32 > marginal8*2+5 {
		t.Fatalf("allocations scaled superlinearly with guardrail count: D=1 %.1f, D=8 %.1f (%.1f/g), D=32 %.1f (%.1f/g)",
			allocs1, allocs8, marginal8, allocs32, marginal32)
	}

	// Verify Stream.Decisions() returns an independent defensive copy.
	engine := multiKeywordStreamEngine(t, 2)
	stream, err := NewStream(engine, Evaluation{}, DefaultWindowBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.PushSegments(context.Background(), frame, deltas); err != nil {
		t.Fatal(err)
	}
	first := stream.Decisions()
	first[0].GuardrailID = "mutated"
	second := stream.Decisions()
	if second[0].GuardrailID == "mutated" {
		t.Fatal("Stream.Decisions() returned aliased slice")
	}
}

func BenchmarkGuardrailStreamingMultiGuardrail(b *testing.B) {
	frame := []byte(strings.Repeat("ordinary safe text ", 256))
	text := string(frame)
	deltas := []Delta{{ID: "stream", Text: text}}
	for _, count := range []int{1, 8, 32} {
		b.Run(fmt.Sprintf("guardrails=%d", count), func(b *testing.B) {
			engine := multiKeywordStreamEngine(b, count)
			b.ReportAllocs()
			b.SetBytes(int64(len(frame) * 100))
			for b.Loop() {
				stream, err := NewStream(engine, Evaluation{}, DefaultWindowBytes)
				if err != nil {
					b.Fatal(err)
				}
				for range 100 {
					if _, err = stream.PushSegments(b.Context(), frame, deltas); err != nil {
						b.Fatal(err)
					}
				}
				if _, err = stream.Finish(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestOutputAsyncValidationAndUnavailable(t *testing.T) {
	t.Parallel()
	if !guardrail.OutputAsync.Valid() || !guardrail.OutputPhase(guardrail.OutputAsync) {
		t.Fatal("OutputAsync must be valid and an OutputPhase")
	}
	rev := Revision{
		ID:            "rev-plugin",
		GuardrailID:   "guard-plugin",
		ProjectID:     "project",
		Name:          "Plugin Guard",
		Type:          "plugin",
		Configuration: json.RawMessage(`{"plugin_id":"example","plugin_version":"` + strings.Repeat("a", 64) + `"}`),
		TimeoutMS:     1000,
		OnError:       guardrail.FailClosed,
	}
	defs := map[string]Revision{rev.ID: rev}

	for _, tc := range []struct {
		name    string
		action  guardrail.Action
		monitor bool
		wantErr bool
	}{
		{name: "annotate_allowed", action: guardrail.Annotate, monitor: false, wantErr: false},
		{name: "monitor_block_allowed", action: guardrail.Block, monitor: true, wantErr: false},
		{name: "monitor_redact_allowed", action: guardrail.Redact, monitor: true, wantErr: false},
		{name: "enforcing_block_rejected", action: guardrail.Block, monitor: false, wantErr: true},
		{name: "enforcing_redact_rejected", action: guardrail.Redact, monitor: false, wantErr: true},
		{name: "mask_rejected", action: guardrail.Mask, monitor: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, err := Compile([]Entry{{
				GuardrailID: rev.GuardrailID,
				RevisionID:  rev.ID,
				Phase:       guardrail.OutputAsync,
				Action:      tc.action,
				Monitor:     tc.monitor,
			}}, defs)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected compile error: %v", err)
			}
			if err := engine.ValidateStream(DefaultWindowBytes); err != nil {
				t.Fatalf("output_async should never conflict with streaming: %v", err)
			}
			res, unavailErr := engine.Unavailable()
			if unavailErr != nil {
				t.Fatalf("output_async Unavailable should not return error: %v", unavailErr)
			}
			if len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.Skipped || res.Decisions[0].Phase != guardrail.OutputAsync {
				t.Fatalf("expected Skipped decision for output_async, got %+v", res.Decisions)
			}
		})
	}
}

func TestZeroWidthStreamConflictAndPostStream(t *testing.T) {
	t.Parallel()
	rev := Revision{
		ID:            "rev-ext",
		GuardrailID:   "guard-ext",
		ProjectID:     "project",
		Name:          "External Guard",
		Type:          "plugin",
		Configuration: json.RawMessage(`{"plugin_id":"example","plugin_version":"` + strings.Repeat("a", 64) + `"}`),
		TimeoutMS:     1000,
		OnError:       guardrail.FailClosed,
	}
	defs := map[string]Revision{rev.ID: rev}

	for _, tc := range []struct {
		name       string
		phase      guardrail.Phase
		action     guardrail.Action
		monitor    bool
		wantErr    bool
		postStream bool
		blocking   bool
	}{
		{name: "output_block_allowed", phase: guardrail.Output, action: guardrail.Block, postStream: true, blocking: true},
		{name: "output_stream_block_allowed", phase: guardrail.OutputStream, action: guardrail.Block, postStream: true, blocking: true},
		{name: "output_annotate_allowed", phase: guardrail.Output, action: guardrail.Annotate, postStream: true, blocking: false},
		{name: "output_stream_monitor_allowed", phase: guardrail.OutputStream, action: guardrail.Block, monitor: true, postStream: true, blocking: false},
		{name: "output_redact_rejected", phase: guardrail.Output, action: guardrail.Redact, wantErr: true, postStream: true, blocking: true},
		{name: "output_stream_redact_rejected", phase: guardrail.OutputStream, action: guardrail.Redact, wantErr: true, postStream: true, blocking: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, err := Compile([]Entry{{
				GuardrailID: rev.GuardrailID,
				RevisionID:  rev.ID,
				Phase:       tc.phase,
				Action:      tc.action,
				Monitor:     tc.monitor,
			}}, defs)
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if got := engine.HasPostStream(); got != tc.postStream {
				t.Fatalf("HasPostStream() = %v, want %v", got, tc.postStream)
			}
			if got := engine.HasBlockingPostStream(); got != tc.blocking {
				t.Fatalf("HasBlockingPostStream() = %v, want %v", got, tc.blocking)
			}
			err = engine.ValidateStream(DefaultWindowBytes)
			if tc.wantErr {
				if !errors.Is(err, ErrSurface) {
					t.Fatalf("ValidateStream() = %v, want ErrSurface", err)
				}
			} else if err != nil {
				t.Fatalf("ValidateStream() = %v, want nil", err)
			}
		})
	}

	// Verify PostStreamOverflow honors fail_closed vs fail_open.
	for _, onError := range []guardrail.OnError{guardrail.FailClosed, guardrail.FailOpen} {
		r := rev
		r.OnError = onError
		engine, err := Compile([]Entry{{
			GuardrailID: r.GuardrailID,
			RevisionID:  r.ID,
			Phase:       guardrail.Output,
			Action:      guardrail.Block,
		}}, map[string]Revision{r.ID: r})
		if err != nil {
			t.Fatal(err)
		}
		res, overflowErr := engine.PostStreamOverflow()
		if onError == guardrail.FailClosed {
			if !errors.Is(overflowErr, ErrBlocked) || len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedClosed {
				t.Fatalf("fail_closed overflow: err=%v decisions=%+v", overflowErr, res.Decisions)
			}
		} else {
			if overflowErr != nil || len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedOpen {
				t.Fatalf("fail_open overflow: err=%v decisions=%+v", overflowErr, res.Decisions)
			}
		}
	}
}

func TestAnnotateNeverFailsClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		action  guardrail.Action
		monitor bool
		onError guardrail.OnError
		want    guardrail.Outcome
	}{
		{name: "annotate_fail_closed", action: guardrail.Annotate, onError: guardrail.FailClosed, want: guardrail.FailedOpen},
		{name: "annotate_fail_open", action: guardrail.Annotate, onError: guardrail.FailOpen, want: guardrail.FailedOpen},
		{name: "monitor_block_fail_closed", action: guardrail.Block, monitor: true, onError: guardrail.FailClosed, want: guardrail.FailedOpen},
		{name: "block_fail_closed", action: guardrail.Block, onError: guardrail.FailClosed, want: guardrail.FailedClosed},
		{name: "redact_fail_closed", action: guardrail.Redact, onError: guardrail.FailClosed, want: guardrail.FailedClosed},
		{name: "mask_fail_closed", action: guardrail.Mask, onError: guardrail.FailClosed, want: guardrail.FailedClosed},
		{name: "block_fail_open", action: guardrail.Block, onError: guardrail.FailOpen, want: guardrail.FailedOpen},
	} {
		t.Run("errorOutcome/"+tc.name, func(t *testing.T) {
			t.Parallel()
			got := errorOutcome(compiledEntry{
				entry:      Entry{Action: tc.action, Monitor: tc.monitor},
				definition: Revision{OnError: tc.onError},
			})
			if got != tc.want {
				t.Fatalf("errorOutcome(%s) = %s, want %s", tc.name, got, tc.want)
			}
		})
	}

	makeAnnotateEngine := func(t *testing.T, phase guardrail.Phase, timeoutMS int64, eval Evaluator) *Engine {
		t.Helper()
		rev := Revision{
			ID:            "rev-annotate",
			GuardrailID:   "guard-annotate",
			ProjectID:     "project",
			Name:          "Annotate Guard",
			Type:          "plugin",
			Configuration: json.RawMessage(`{"plugin_id":"example","plugin_version":"` + strings.Repeat("a", 64) + `"}`),
			TimeoutMS:     timeoutMS,
			OnError:       guardrail.FailClosed,
		}
		engine, err := Compile([]Entry{{
			GuardrailID: rev.GuardrailID,
			RevisionID:  rev.ID,
			Phase:       phase,
			Action:      guardrail.Annotate,
		}}, map[string]Revision{rev.ID: rev})
		if err != nil {
			t.Fatal(err)
		}
		if eval != nil {
			engine = engine.Bind(eval)
		}
		return engine
	}

	t.Run("EvaluatePostStream/detector_error", func(t *testing.T) {
		t.Parallel()
		for _, phase := range []guardrail.Phase{guardrail.Output, guardrail.OutputStream} {
			engine := makeAnnotateEngine(t, phase, 1000, EvaluatorFunc(func(context.Context, Revision, Spec, Evaluation) (Verdict, error) {
				return Verdict{}, errors.New("evaluator unavailable")
			}))
			if engine.HasBlockingPostStream() {
				t.Fatalf("phase %s: annotate should not be blocking post-stream", phase)
			}
			res, err := engine.EvaluatePostStream(t.Context(), Evaluation{Segments: []Segment{{ID: "s", Text: "hello"}}}, nil)
			if err != nil {
				t.Fatalf("phase %s: EvaluatePostStream err = %v, want nil", phase, err)
			}
			if len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedOpen {
				t.Fatalf("phase %s: decisions = %+v, want 1 failed_open", phase, res.Decisions)
			}
		}
	})

	t.Run("EvaluatePostStream/timeout", func(t *testing.T) {
		t.Parallel()
		engine := makeAnnotateEngine(t, guardrail.Output, 10, EvaluatorFunc(func(ctx context.Context, _ Revision, _ Spec, _ Evaluation) (Verdict, error) {
			<-ctx.Done()
			return Verdict{}, ctx.Err()
		}))
		res, err := engine.EvaluatePostStream(t.Context(), Evaluation{Segments: []Segment{{ID: "s", Text: "hello"}}}, nil)
		if err != nil {
			t.Fatalf("EvaluatePostStream timeout err = %v, want nil", err)
		}
		if len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedOpen {
			t.Fatalf("decisions = %+v, want 1 failed_open", res.Decisions)
		}
	})

	t.Run("PostStreamOverflow", func(t *testing.T) {
		t.Parallel()
		engine := makeAnnotateEngine(t, guardrail.Output, 1000, nil)
		res, err := engine.PostStreamOverflow()
		if err != nil {
			t.Fatalf("PostStreamOverflow err = %v, want nil", err)
		}
		if len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedOpen || !slices.Equal(res.Decisions[0].Categories, []string{"content.too_large"}) {
			t.Fatalf("decisions = %+v, want 1 failed_open content.too_large", res.Decisions)
		}
	})

	t.Run("AsyncOverflow", func(t *testing.T) {
		t.Parallel()
		engine := makeAnnotateEngine(t, guardrail.OutputAsync, 1000, nil)
		res := engine.AsyncOverflow()
		if len(res.Decisions) != 1 || res.Decisions[0].Outcome != guardrail.FailedOpen || !slices.Equal(res.Decisions[0].Categories, []string{"content.too_large"}) {
			t.Fatalf("decisions = %+v, want 1 failed_open content.too_large", res.Decisions)
		}
	})
}
