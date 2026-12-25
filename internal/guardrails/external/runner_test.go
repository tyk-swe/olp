package external

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func vendorConfiguration(endpoint, parameters string) json.RawMessage {
	return json.RawMessage(`{"endpoint":` + strconv.Quote(endpoint) + `,"credential_ref":"credential","content_egress":true` + strings.TrimSuffix(`,"parameters":`+parameters, `,"parameters":`) + `}`)
}

func fakeRunner(t *testing.T, handler http.HandlerFunc) (*Runner, string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &Runner{Egress: egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}, Clients: egress.NewConnectionClientCache(8)}, server.URL
}

var testCaller = guardrails.Caller{Credential: func(context.Context, string) ([]byte, error) {
	return []byte(`{"api_key":"opaque-api-key","signing_key":"01234567890123456789012345678901","access_key_id":"ACCESS","secret_access_key":"SECRET"}`), nil
}}

func TestModelGuardrailAliases(t *testing.T) {
	for _, tc := range []struct{ kind, config string }{
		{"decision_model", `{"route":"judge","rule":{"pointer":"/blocked","equals":true,"category":"policy.decision"}}`},
		{"semantic_guard", `{"route":"embeddings","semantic":{"category":"policy.semantic","similarity_threshold":0.8,"utterances":["unsafe request"]}}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			calls := 0
			runner := (&Runner{}).For(guardrails.Caller{Model: func(context.Context, guardrails.Revision, guardrails.ModelSpec, guardrails.Evaluation) (guardrails.Verdict, error) {
				calls++
				return guardrails.Flag("policy.test"), nil
			}})
			engine := testEngine(t, guardrails.Kind(tc.kind), tc.config, guardrail.Input, guardrail.Block, false, runner)
			evaluation := guardrails.Evaluation{Phase: guardrail.Input, Segments: []guardrails.Segment{{ID: "s", Text: "text"}}, InternalModel: true}
			result, err := engine.Evaluate(t.Context(), evaluation, nil)
			if err != nil || calls != 0 || len(result.Decisions) != 1 || result.Decisions[0].Outcome != "skipped" {
				t.Fatalf("recursive model was not skipped: %+v %v", result, err)
			}
			evaluation.InternalModel = false
			_, err = engine.Evaluate(t.Context(), evaluation, nil)
			if !errors.Is(err, guardrails.ErrBlocked) || calls != 1 {
				t.Fatalf("accounted model evaluator was not selected: calls=%d error=%v", calls, err)
			}
		})
	}
}

func TestVendorInterventionWithoutReplacement(t *testing.T) {
	for _, kind := range []string{"generic_guardrail_api", "deepkeep", "qostodian_nexus", "noma_v2", "straiker", "ovalix"} {
		for _, action := range []guardrail.Action{guardrail.Block, guardrail.Redact} {
			for _, policy := range []guardrail.OnError{guardrail.FailClosed, guardrail.FailOpen} {
				t.Run(kind+"/"+string(action)+"/"+string(policy), func(t *testing.T) {
					runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, _ *http.Request) {
						if kind == "ovalix" {
							_, _ = io.WriteString(w, `{"action_type":"anonymize","modified_data":{"content":"unchanged"}}`)
							return
						}
						_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","texts":["unchanged"]}`)
					})
					parameters := json.RawMessage(`{}`)
					if kind == "deepkeep" {
						parameters = json.RawMessage(`{"firewall_id":"firewall"}`)
					} else if kind == "ovalix" {
						parameters = json.RawMessage(`{"application_id":"app","checkpoint_id":"checkpoint","actor":"caller"}`)
					}
					config := vendorConfiguration(endpoint, string(parameters))
					definition := guardrails.Revision{ID: "revision", GuardrailID: "guard", Type: guardrails.Kind(kind), Configuration: config, TimeoutMS: 1000, OnError: policy}
					engine, err := compileBound([]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: guardrail.Input, Action: action}}, map[string]guardrails.Revision{"revision": definition}, runner.For(testCaller))
					if err != nil {
						t.Fatal(err)
					}
					result, err := evaluateText(t, engine, "unchanged", guardrail.Input, nil)
					if err != guardrails.ErrBlocked || result.Changed || len(result.Decisions) != 1 || len(result.Decisions[0].Categories) == 0 {
						t.Fatalf("explicit intervention lost: %+v error=%v", result, err)
					}
				})
			}
		}
	}
}

func TestNamedVendorPolicyCompilation(t *testing.T) {
	for _, tc := range []struct {
		name, kind     string
		phase          guardrail.Phase
		action         guardrail.Action
		monitor, valid bool
	}{
		{"moderation_blocks", "openai_moderation", guardrail.Input, guardrail.Block, false, true},
		{"moderation_cannot_rewrite", "openai_moderation", guardrail.Input, guardrail.Redact, false, false},
		{"legacy_lakera_no_output", "lakera_v1", guardrail.Output, guardrail.Block, false, false},
		{"javelin_no_output", "javelin", guardrail.OutputStream, guardrail.Annotate, false, false},
		{"headroom_only_sync_input", "headroom", guardrail.InputParallel, guardrail.Block, false, false},
		{"transformation_sync_input", "guardrails_ai", guardrail.Input, guardrail.Mask, false, true},
		{"transformation_output", "guardrails_ai", guardrail.OutputStream, guardrail.Redact, false, true},
		{"parallel_cannot_rewrite", "guardrails_ai", guardrail.InputParallel, guardrail.Redact, false, false},
		{"parallel_monitors", "guardrails_ai", guardrail.InputParallel, guardrail.Redact, true, true},
		{"tools_block", "builtin.tool_permission", guardrail.Input, guardrail.Block, false, true},
		{"tools_no_rewrite", "builtin.tool_permission", guardrail.Output, guardrail.Redact, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := json.RawMessage(`{"endpoint":"https://guardrail.example/scan","credential_ref":"credential","content_egress":true}`)
			if tc.kind == "builtin.tool_permission" {
				config = json.RawMessage(`{}`)
			}
			definition := guardrails.Revision{ID: "revision", GuardrailID: "guard", Type: guardrails.Kind(tc.kind), Configuration: config, TimeoutMS: 1000, OnError: guardrail.FailClosed}
			_, err := guardrails.Compile([]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: tc.phase, Action: tc.action, Monitor: tc.monitor}}, map[string]guardrails.Revision{"revision": definition})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t error=%v", tc.valid, err)
			}
		})
	}
}

func TestVendorRequestsMapRoles(t *testing.T) {
	for _, tc := range []struct {
		phase guardrail.Phase
		role  guardrails.Role
		want  string
	}{
		{guardrail.Input, guardrails.Developer, "system"},
		{guardrail.Input, guardrails.System, "system"},
		{guardrail.Input, guardrails.Assistant, "assistant"},
		{guardrail.Input, guardrails.Tool, "user"},
		{guardrail.Input, "", "user"},
		{guardrail.Output, guardrails.User, "assistant"},
	} {
		t.Run(string(tc.phase)+"/"+string(tc.role), func(t *testing.T) {
			runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Messages []struct {
						Role string `json:"role"`
					} `json:"messages"`
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 1 || body.Messages[0].Role != tc.want {
					t.Errorf("messages %+v, want role %s", body.Messages, tc.want)
				}
				_, _ = io.WriteString(w, `{"required_action":{},"analysis_result":{}}`)
			})
			d := guardrails.Revision{ID: "revision", GuardrailID: "guard", Type: "aim", Configuration: vendorConfiguration(endpoint, ""), TimeoutMS: 1000, OnError: guardrail.FailClosed}
			spec, err := guardrails.ParseRevision(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runner.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{Phase: tc.phase, Segments: []guardrails.Segment{{ID: "s", Role: tc.role, Text: "text"}}}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func testEngine(t testing.TB, kind guardrails.Kind, config string, phase guardrail.Phase, action guardrail.Action, monitor bool, external guardrails.Evaluator) *guardrails.Engine {
	t.Helper()
	d := guardrails.Revision{ID: "revision", GuardrailID: "guard", ProjectID: "project", Type: kind, Configuration: json.RawMessage(config), TimeoutMS: 1000, OnError: guardrail.FailClosed}
	e, err := compileBound([]guardrails.Entry{{GuardrailID: d.GuardrailID, RevisionID: d.ID, Phase: phase, Action: action, Monitor: monitor}}, map[string]guardrails.Revision{d.ID: d}, external)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func compileBound(entries []guardrails.Entry, definitions map[string]guardrails.Revision, external guardrails.Evaluator) (*guardrails.Engine, error) {
	engine, err := guardrails.Compile(entries, definitions)
	if err != nil {
		return nil, err
	}
	return engine.Bind(external), nil
}
func evaluateText(t testing.TB, e *guardrails.Engine, text string, phase guardrail.Phase, m *guardrails.Masking) (guardrails.Result, error) {
	t.Helper()
	return e.Evaluate(context.Background(), guardrails.Evaluation{Phase: phase, Segments: []guardrails.Segment{{ID: "text", Text: text}}}, m)
}

func makeSegments(n int) []guardrails.Segment {
	segments := make([]guardrails.Segment, n)
	for i := range n {
		segments[i] = guardrails.Segment{
			ID:   "seg-" + strconv.Itoa(i),
			Role: guardrails.User,
			Text: "segment-" + strconv.Itoa(i),
		}
	}
	return segments
}

func TestVendorSegmentConcurrencyBounded(t *testing.T) {
	for _, tc := range []struct {
		name               string
		segmentConcurrency int
		segments           int
		wantMax            int
		wantMinConcurrent  int
	}{
		{"default_cap", 0, 16, DefaultSegmentConcurrency, 2},
		{"custom_cap", 3, 12, 3, 3},
		{"clamped_to_max", MaxSegmentConcurrency + 16, MaxSegmentConcurrency + 8, MaxSegmentConcurrency, DefaultSegmentConcurrency + 1},
		{"clamped_to_segment_count", 8, 3, 3, 2},
		{"single_segment_direct", 8, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inFlight, maxInFlight, totalCalls atomic.Int64
			runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, _ *http.Request) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				totalCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				_, _ = io.WriteString(w, `{"action":"NONE","texts":[]}`)
			})
			runner.SegmentConcurrency = tc.segmentConcurrency

			d := guardrails.Revision{
				ID:            "revision-" + tc.name,
				GuardrailID:   "guard",
				Type:          "generic_guardrail_api",
				Configuration: vendorConfiguration(endpoint, ""),
				TimeoutMS:     5000,
				OnError:       guardrail.FailClosed,
			}
			spec, err := guardrails.ParseRevision(d)
			if err != nil {
				t.Fatal(err)
			}
			verdict, err := runner.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{
				Phase:    guardrail.Input,
				Segments: makeSegments(tc.segments),
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if verdict.Flagged() {
				t.Fatalf("expected unflagged verdict, got %+v", verdict)
			}
			if got := int(totalCalls.Load()); got != tc.segments {
				t.Fatalf("calls=%d, want %d", got, tc.segments)
			}
			peak := int(maxInFlight.Load())
			if peak > tc.wantMax {
				t.Fatalf("peak in-flight=%d exceeded cap %d", peak, tc.wantMax)
			}
			if peak < tc.wantMinConcurrent {
				t.Fatalf("peak in-flight=%d below expected minimum concurrency %d", peak, tc.wantMinConcurrent)
			}
		})
	}
}

func TestVendorSegmentConcurrencyRegression(t *testing.T) {
	// Barrier requires at least 2 requests to be in-flight simultaneously before
	// either can complete. Reverts to sequential execution will hit the timeout
	// and fail deterministically.
	var arrived atomic.Int64
	release := make(chan struct{})
	var releaseOnce sync.Once

	runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
		if arrived.Add(1) >= 2 {
			releaseOnce.Do(func() { close(release) })
		}
		select {
		case <-release:
		case <-r.Context().Done():
			http.Error(w, "canceled", http.StatusRequestTimeout)
			return
		}
		_, _ = io.WriteString(w, `{"action":"NONE","texts":[]}`)
	})

	d := guardrails.Revision{
		ID:            "revision-regression",
		GuardrailID:   "guard",
		Type:          "generic_guardrail_api",
		Configuration: vendorConfiguration(endpoint, ""),
		TimeoutMS:     1500,
		OnError:       guardrail.FailClosed,
	}
	spec, err := guardrails.ParseRevision(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{
		Phase:    guardrail.Input,
		Segments: makeSegments(4),
	}); err != nil {
		t.Fatalf("expected concurrent segment calls to satisfy barrier, got error: %v", err)
	}
}

func TestVendorVerdictDeterministicOrder(t *testing.T) {
	t.Run("categories_order", func(t *testing.T) {
		segments := []guardrails.Segment{
			{ID: "seg-0", Role: guardrails.User, Kind: guardrails.Text, Text: "prompt-0"},
			{ID: "seg-1", Role: guardrails.Tool, Kind: guardrails.ToolResult, Text: "doc-1"},
			{ID: "seg-2", Role: guardrails.User, Kind: guardrails.Text, Text: "prompt-2"},
			{ID: "seg-3", Role: guardrails.Tool, Kind: guardrails.ToolResult, Text: "doc-3"},
		}
		handler := func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				UserPrompt string   `json:"userPrompt"`
				Documents  []string `json:"documents"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body.UserPrompt == "prompt-0" {
				// Delay seg-0 so seg-1 (document_attack) finishes first.
				time.Sleep(40 * time.Millisecond)
			} else if body.UserPrompt == "prompt-2" {
				time.Sleep(20 * time.Millisecond)
			}
			if len(body.Documents) > 0 {
				_, _ = io.WriteString(w, `{"documentsAnalysis":[{"attackDetected":true}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"userPromptAnalysis":{"attackDetected":true}}`)
		}

		serialRunner, serialEndpoint := fakeRunner(t, handler)
		serialRunner.SegmentConcurrency = 1
		concRunner, concEndpoint := fakeRunner(t, handler)
		concRunner.SegmentConcurrency = 4

		eval := func(r *Runner, endpoint string) guardrails.Verdict {
			d := guardrails.Revision{
				ID:            "revision-cat",
				GuardrailID:   "guard",
				Type:          "azure.prompt_shields",
				Configuration: vendorConfiguration(endpoint, ""),
				TimeoutMS:     5000,
				OnError:       guardrail.FailClosed,
			}
			spec, err := guardrails.ParseRevision(d)
			if err != nil {
				t.Fatal(err)
			}
			v, err := r.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{Phase: guardrail.Input, Segments: segments})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}

		serialVerdict := eval(serialRunner, serialEndpoint)
		concVerdict := eval(concRunner, concEndpoint)
		wantCategories := []string{"vendor.prompt_attack", "vendor.document_attack"}
		if !slices.Equal(serialVerdict.Categories(), wantCategories) {
			t.Fatalf("serial categories=%v, want %v", serialVerdict.Categories(), wantCategories)
		}
		if !slices.Equal(concVerdict.Categories(), serialVerdict.Categories()) {
			t.Fatalf("concurrent categories=%v != serial categories=%v", concVerdict.Categories(), serialVerdict.Categories())
		}
	})

	t.Run("redactions_order", func(t *testing.T) {
		segments := makeSegments(4)
		handler := func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Texts []string `json:"texts"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Texts) != 1 {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			switch body.Texts[0] {
			case "segment-0":
				time.Sleep(45 * time.Millisecond)
				_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","texts":["clean-0"]}`)
			case "segment-1":
				time.Sleep(30 * time.Millisecond)
				_, _ = io.WriteString(w, `{"action":"NONE","texts":[]}`)
			case "segment-2":
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","texts":["clean-2"]}`)
			case "segment-3":
				_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","texts":["clean-3"]}`)
			}
		}

		serialRunner, serialEndpoint := fakeRunner(t, handler)
		serialRunner.SegmentConcurrency = 1
		concRunner, concEndpoint := fakeRunner(t, handler)
		concRunner.SegmentConcurrency = 4

		eval := func(r *Runner, endpoint string) guardrails.Verdict {
			d := guardrails.Revision{
				ID:            "revision-redact",
				GuardrailID:   "guard",
				Type:          "generic_guardrail_api",
				Configuration: vendorConfiguration(endpoint, ""),
				TimeoutMS:     5000,
				OnError:       guardrail.FailClosed,
			}
			spec, err := guardrails.ParseRevision(d)
			if err != nil {
				t.Fatal(err)
			}
			v, err := r.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{Phase: guardrail.Input, Segments: segments})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}

		serialVerdict := eval(serialRunner, serialEndpoint)
		concVerdict := eval(concRunner, concEndpoint)
		if !slices.Equal(concVerdict.Categories(), serialVerdict.Categories()) {
			t.Fatalf("categories=%v, want %v", concVerdict.Categories(), serialVerdict.Categories())
		}
		if !slices.Equal(concVerdict.Redactions(), serialVerdict.Redactions()) {
			t.Fatalf("redactions=%+v, want %+v", concVerdict.Redactions(), serialVerdict.Redactions())
		}
		if len(concVerdict.Redactions()) != 3 {
			t.Fatalf("expected 3 redactions, got %+v", concVerdict.Redactions())
		}
	})

	t.Run("flagged_without_spans_drops_all_repairs", func(t *testing.T) {
		segments := makeSegments(4)
		handler := func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Texts []string `json:"texts"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Texts) != 1 {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			switch body.Texts[0] {
			case "segment-0":
				// Slowest segment has no replacement spans (BLOCKED).
				time.Sleep(40 * time.Millisecond)
				_, _ = io.WriteString(w, `{"action":"BLOCKED","texts":[]}`)
			default:
				_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","texts":["redacted"]}`)
			}
		}

		serialRunner, serialEndpoint := fakeRunner(t, handler)
		serialRunner.SegmentConcurrency = 1
		concRunner, concEndpoint := fakeRunner(t, handler)
		concRunner.SegmentConcurrency = 4

		eval := func(r *Runner, endpoint string) guardrails.Verdict {
			d := guardrails.Revision{
				ID:            "revision-partial",
				GuardrailID:   "guard",
				Type:          "generic_guardrail_api",
				Configuration: vendorConfiguration(endpoint, ""),
				TimeoutMS:     5000,
				OnError:       guardrail.FailClosed,
			}
			spec, err := guardrails.ParseRevision(d)
			if err != nil {
				t.Fatal(err)
			}
			v, err := r.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{Phase: guardrail.Input, Segments: segments})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}

		serialVerdict := eval(serialRunner, serialEndpoint)
		concVerdict := eval(concRunner, concEndpoint)
		if !slices.Equal(concVerdict.Categories(), serialVerdict.Categories()) {
			t.Fatalf("categories=%v, want %v", concVerdict.Categories(), serialVerdict.Categories())
		}
		if len(serialVerdict.Redactions()) != 0 || len(concVerdict.Redactions()) != 0 {
			t.Fatalf("expected empty redactions when one flagged segment lacks spans: serial=%+v conc=%+v", serialVerdict.Redactions(), concVerdict.Redactions())
		}
	})
}

func TestVendorSegmentErrorCancelsSiblingsAndCountsOnce(t *testing.T) {
	var (
		siblingsWaiting atomic.Int64
		siblingsCancel  atomic.Int64
		failNow         atomic.Bool
		siblingsReady   = make(chan struct{})
		readyOnce       sync.Once
	)
	failNow.Store(true)

	runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Texts []string `json:"texts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Texts) != 1 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if !failNow.Load() {
			_, _ = io.WriteString(w, `{"action":"NONE","texts":[]}`)
			return
		}
		if body.Texts[0] == "segment-0" {
			// Wait until at least 3 sibling requests are in-flight before failing.
			select {
			case <-siblingsReady:
			case <-r.Context().Done():
				return
			}
			http.Error(w, "upstream failure", http.StatusInternalServerError)
			return
		}
		if siblingsWaiting.Add(1) >= 3 {
			readyOnce.Do(func() { close(siblingsReady) })
		}
		<-r.Context().Done()
		siblingsCancel.Add(1)
	})
	runner.SegmentConcurrency = 8

	d := guardrails.Revision{
		ID:            "revision-cancel",
		GuardrailID:   "guard",
		Type:          "generic_guardrail_api",
		Configuration: vendorConfiguration(endpoint, ""),
		TimeoutMS:     5000,
		OnError:       guardrail.FailClosed,
	}
	spec, err := guardrails.ParseRevision(d)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err = runner.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{
		Phase:    guardrail.Input,
		Segments: makeSegments(8),
	})
	elapsed := time.Since(start)
	if !errors.Is(err, guardrails.ErrEvaluation) {
		t.Fatalf("expected ErrEvaluation, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected prompt sibling cancellation, took %v", elapsed)
	}

	// Wait briefly for server handler goroutines to observe context cancellation.
	deadline := time.Now().Add(time.Second)
	for siblingsCancel.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := siblingsCancel.Load(); got < 3 {
		t.Fatalf("expected >= 3 canceled sibling requests, got %d", got)
	}

	// Circuit breaker must have incremented exactly once for the evaluation.
	runner.mu.Lock()
	failures := runner.breakers[d.ID].failures
	runner.mu.Unlock()
	if failures != 1 {
		t.Fatalf("circuit breaker failures=%d, want 1", failures)
	}

	// Because failures == 1 (< 5), a subsequent healthy evaluation must succeed
	// and reset the breaker rather than being rejected as open.
	failNow.Store(false)
	if _, err := runner.For(testCaller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{
		Phase:    guardrail.Input,
		Segments: makeSegments(4),
	}); err != nil {
		t.Fatalf("expected subsequent healthy evaluation to succeed, got %v", err)
	}
	runner.mu.Lock()
	failuresAfter := runner.breakers[d.ID].failures
	runner.mu.Unlock()
	if failuresAfter != 0 {
		t.Fatalf("circuit breaker failures after recovery=%d, want 0", failuresAfter)
	}
}

func BenchmarkVendorVerdictConcurrency(b *testing.B) {
	const simulatedDelay = 20 * time.Millisecond

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(simulatedDelay)
		_, _ = io.WriteString(w, `{"action":"NONE","texts":[]}`)
	}))
	b.Cleanup(server.Close)

	for _, segCount := range []int{16, 32} {
		segments := makeSegments(segCount)
		for _, mode := range []struct {
			name        string
			concurrency int
		}{
			{"serial", 1},
			{"concurrent_8", DefaultSegmentConcurrency},
		} {
			b.Run("segments="+strconv.Itoa(segCount)+"/"+mode.name, func(b *testing.B) {
				runner := &Runner{
					Egress:             egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}},
					Clients:            egress.NewConnectionClientCache(8),
					SegmentConcurrency: mode.concurrency,
				}
				d := guardrails.Revision{
					ID:            "bench-" + strconv.Itoa(segCount) + "-" + mode.name,
					GuardrailID:   "guard",
					Type:          "generic_guardrail_api",
					Configuration: vendorConfiguration(server.URL, ""),
					TimeoutMS:     30000,
					OnError:       guardrail.FailClosed,
				}
				spec, err := guardrails.ParseRevision(d)
				if err != nil {
					b.Fatal(err)
				}
				eval := runner.For(testCaller)
				req := guardrails.Evaluation{Phase: guardrail.Input, Segments: segments}

				b.ResetTimer()
				for b.Loop() {
					if _, err := eval.Evaluate(b.Context(), d, spec, req); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
