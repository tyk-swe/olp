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
	"testing"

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
