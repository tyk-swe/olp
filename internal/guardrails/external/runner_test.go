package external

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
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

func TestNamedVendorFailurePoliciesAndCircuitIsolation(t *testing.T) {
	var calls atomic.Int32
	runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"content":"sensitive","results":[{}]}`)
	})
	config := vendorConfiguration(endpoint, "")
	for _, policy := range []guardrail.OnError{guardrail.FailOpen, guardrail.FailClosed} {
		d := guardrails.Revision{ID: string(policy), GuardrailID: "g", Type: "openai_moderation", Configuration: config, TimeoutMS: 1000, OnError: policy}
		engine, err := compileBound([]guardrails.Entry{{GuardrailID: "g", RevisionID: d.ID, Phase: guardrail.Input, Action: guardrail.Block}}, map[string]guardrails.Revision{d.ID: d}, runner.For(testCaller))
		if err != nil {
			t.Fatal(err)
		}
		for range 6 {
			result, err := engine.Evaluate(t.Context(), guardrails.Evaluation{Phase: guardrail.Input, Segments: []guardrails.Segment{{ID: "s", Text: "secret"}}}, nil)
			if (policy == guardrail.FailClosed) != (err != nil) || len(result.Decisions) != 1 {
				t.Fatalf("failure policy %s: %+v, %v", policy, result, err)
			}
			encoded, _ := json.Marshal(result.Decisions)
			if strings.Contains(string(encoded), "sensitive") || strings.Contains(string(encoded), "secret") {
				t.Fatal("vendor payload leaked into evidence")
			}
		}
	}
	if calls.Load() != 10 {
		t.Fatalf("circuits were not isolated per revision or did not open: %d calls", calls.Load())
	}
}

func TestExternalDeadlineIncludesCredentialResolution(t *testing.T) {
	runner, endpoint := fakeRunner(t, func(http.ResponseWriter, *http.Request) { t.Error("request after credential deadline") })
	caller := guardrails.Caller{Credential: func(ctx context.Context, _ string) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("credential lookup has no deadline")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	config := vendorConfiguration(endpoint, "")
	d := guardrails.Revision{ID: "timeout", GuardrailID: "g", Type: "openai_moderation", Configuration: config, TimeoutMS: 5, OnError: guardrail.FailClosed}
	spec, err := guardrails.ParseRevision(d)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = runner.For(caller).Evaluate(t.Context(), d, spec, guardrails.Evaluation{Phase: guardrail.Input, Segments: []guardrails.Segment{{ID: "s", Text: "secret"}}})
	if !errors.Is(err, guardrails.ErrEvaluation) || time.Since(started) > time.Second {
		t.Fatalf("deadline was not enforced: %v", err)
	}
}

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

func TestVendorTransformationRequiresEveryFlaggedSegment(t *testing.T) {
	for _, failurePolicy := range []guardrail.OnError{guardrail.FailClosed, guardrail.FailOpen} {
		t.Run(string(failurePolicy), func(t *testing.T) {
			runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Texts []string `json:"texts"`
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Texts) != 1 {
					t.Error("invalid request")
					w.WriteHeader(400)
					return
				}
				if request.Texts[0] == "private first" {
					_, _ = io.WriteString(w, `{"action":"GUARDRAIL_INTERVENED","texts":["safe"]}`)
				} else {
					_, _ = io.WriteString(w, `{"action":"BLOCKED"}`)
				}
			})
			config := vendorConfiguration(endpoint, "")
			definition := guardrails.Revision{ID: "mixed", GuardrailID: "guard", Type: "generic_guardrail_api", Configuration: config, TimeoutMS: 1000, OnError: failurePolicy}
			engine, err := compileBound([]guardrails.Entry{{GuardrailID: "guard", RevisionID: "mixed", Phase: guardrail.Input, Action: guardrail.Redact}}, map[string]guardrails.Revision{"mixed": definition}, runner.For(testCaller))
			if err != nil {
				t.Fatal(err)
			}
			input := []guardrails.Segment{{ID: "first", Text: "private first"}, {ID: "second", Text: "unsafe second"}}
			result, err := engine.Evaluate(t.Context(), guardrails.Evaluation{Phase: guardrail.Input, Segments: input}, nil)
			if err != guardrails.ErrBlocked || result.Changed {
				t.Fatalf("partially sanitized unsafe content escaped: %+v error=%v", result, err)
			}
			if len(result.Decisions) != 1 || result.Decisions[0].Outcome != "failed_closed" {
				t.Fatalf("wrong evidence: %+v", result.Decisions)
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

func TestConductIdentityFailuresRemainPolicyBlocks(t *testing.T) {
	for _, reply := range []string{"error", "structured", "unavailable"} {
		for _, policy := range []guardrail.OnError{guardrail.FailOpen, guardrail.FailClosed} {
			t.Run(reply+"/"+string(policy), func(t *testing.T) {
				runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
					var request map[string]any
					_ = json.NewDecoder(r.Body).Decode(&request)
					response := map[string]any{"jsonrpc": "2.0", "id": request["id"]}
					switch reply {
					case "error":
						response["error"] = map[string]any{"code": -32000, "data": map[string]bool{"identity_required": true}}
					case "structured":
						response["result"] = map[string]any{"structuredContent": map[string]bool{"identity_required": true}}
					case "unavailable":
						response["result"] = map[string]any{"content": []any{map[string]string{"type": "text", "text": "ok"}}}
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(response)
				})
				config := vendorConfiguration(endpoint, "")
				definition := guardrails.Revision{ID: "revision", GuardrailID: "guard", Type: "conduct", Configuration: config, TimeoutMS: 1000, OnError: policy}
				engine, err := compileBound([]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: guardrail.Input, Action: guardrail.Block}}, map[string]guardrails.Revision{"revision": definition}, runner.For(testCaller))
				if err != nil {
					t.Fatal(err)
				}
				result, err := evaluateText(t, engine, "content", guardrail.Input, nil)
				wantBlocked := reply != "unavailable" || policy == guardrail.FailClosed
				if (err == guardrails.ErrBlocked) != wantBlocked || len(result.Decisions) != 1 {
					t.Fatalf("identity failure result=%+v error=%v", result, err)
				}
				if reply != "unavailable" && result.Decisions[0].Outcome != "blocked" {
					t.Fatalf("identity denial became an availability error: %+v", result.Decisions)
				}
			})
		}
	}
}

func TestLassoTransformationRequiresEveryFinding(t *testing.T) {
	for _, tc := range []struct {
		name, findings string
		blocked        bool
	}{
		{"mask_only", `{"pii":[{"action":"AUTO_MASKING"}]}`, false},
		{"warning_same_category", `{"pii":[{"action":"AUTO_MASKING"},{"action":"WARN"}]}`, true},
		{"warning_other_category", `{"pii":[{"action":"AUTO_MASKING"}],"jailbreak":[{"action":"WARN"}]}`, true},
		{"block_other_category", `{"pii":[{"action":"AUTO_MASKING"}],"jailbreak":[{"action":"BLOCK"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, policy := range []guardrail.OnError{guardrail.FailClosed, guardrail.FailOpen} {
				t.Run(string(policy), func(t *testing.T) {
					runner, endpoint := fakeRunner(t, func(w http.ResponseWriter, _ *http.Request) {
						_, _ = io.WriteString(w, `{"violations_detected":true,"findings":`+tc.findings+`,"messages":[{"content":"masked"}]}`)
					})
					config := vendorConfiguration(endpoint, `{"mask":true}`)
					definition := guardrails.Revision{ID: "revision", GuardrailID: "guard", Type: "lasso", Configuration: config, TimeoutMS: 1000, OnError: policy}
					engine, err := compileBound([]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: guardrail.Input, Action: guardrail.Redact}}, map[string]guardrails.Revision{"revision": definition}, runner.For(testCaller))
					if err != nil {
						t.Fatal(err)
					}
					result, err := evaluateText(t, engine, "private and unsafe", guardrail.Input, nil)
					if tc.blocked {
						if err != guardrails.ErrBlocked || result.Changed {
							t.Fatalf("partial repair escaped: %+v error=%v", result, err)
						}
					} else if err != nil || !result.Changed || result.Segments[0].Text != "masked" {
						t.Fatalf("complete repair failed: %+v error=%v", result, err)
					}
				})
			}
		})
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
