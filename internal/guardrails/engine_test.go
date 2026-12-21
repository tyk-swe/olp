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
