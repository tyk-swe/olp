package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/plugin/abi"
)

func installTestGuardrail(t *testing.T, h *harness, phase guardrail.Phase, action guardrail.Action, kind guardrails.Kind, configuration string) {
	t.Helper()
	current := h.rt.release
	snapshot := current.Snapshot().Clone()
	route := snapshot.Routes[routeSlug]
	snapshot.Guardrails = &guardrails.Registry{Definitions: map[string]guardrails.Revision{"revision": {ID: "revision", Revision: 7, GuardrailID: "guard", ProjectID: "installation", Name: "Guard", Type: kind, Configuration: json.RawMessage(configuration), TimeoutMS: 1000, OnError: guardrail.FailClosed}}, Policies: map[string]guardrails.PolicyRevision{"policy-revision": {ID: "policy-revision", PolicyID: "policy", ProjectID: "installation", Entries: []guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: phase, Action: action}}}}, Attachments: []guardrails.Attachment{{ID: "attachment", Scope: "route", ScopeID: route.ID, PolicyRevisionID: "policy-revision"}}}
	credentials := map[string][]byte{}
	for _, provider := range snapshot.Providers {
		for _, slot := range provider.Slots {
			if slot.CredentialID != nil {
				credentials[*slot.CredentialID], _ = current.Credential(*slot.CredentialID)
			}
		}
	}
	installed, err := release.NewRelease(current.ID, current.Sequence, snapshot, credentials)
	if err != nil {
		t.Fatal(err)
	}
	h.rt.release = installed
}

func streamedChat(deltas ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, delta := range deltas {
			frame, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": delta}}}})
			_, _ = io.WriteString(w, "data: "+string(frame)+"\n\n")
			w.(http.Flusher).Flush()
		}
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}
}

func installModelGuardrailScenario(t *testing.T, h *harness, kind guardrails.Kind, configuration string, configureEval func(snapshot *routing.Snapshot, evalProvider *routing.Provider, evalRoute *routing.Route)) {
	t.Helper()
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		mainRoute := snapshot.Routes[routeSlug]
		evalRouteID := uuid.NewString()
		evalRoute := routing.Route{
			ID: evalRouteID, RoutingID: evalRouteID, RevisionID: uuid.NewString(), Revision: 1, PublishedAt: time.Now(),
			Slug: "judge", Operations: []string{"generation"}, MaxAttempts: 1, OverallTimeout: 5000,
			Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets:  []routing.Target{{ID: uuid.NewString(), RoutingID: uuid.NewString(), ProviderID: b.ID, ProviderModel: modelB, Priority: 0, Weight: 1, Timeout: 2000}},
		}
		mainRoute.Targets = mainRoute.Targets[:1]
		snapshot.Routes[routeSlug] = mainRoute
		snapshot.Guardrails = &guardrails.Registry{
			Definitions: map[string]guardrails.Revision{
				"eval-rev": {
					ID: "eval-rev", GuardrailID: "model-guard", ProjectID: "installation", Name: "Model Guard",
					Type: kind, Configuration: json.RawMessage(configuration), TimeoutMS: 2000, OnError: guardrail.FailClosed,
				},
			},
			Policies: map[string]guardrails.PolicyRevision{
				"eval-pol": {
					ID: "eval-pol", PolicyID: "policy", ProjectID: "installation",
					Entries: []guardrails.Entry{{GuardrailID: "model-guard", RevisionID: "eval-rev", Phase: guardrail.Input, Action: guardrail.Block}},
				},
			},
			Attachments: []guardrails.Attachment{
				{ID: "eval-att", Scope: "route", ScopeID: mainRoute.ID, PolicyRevisionID: "eval-pol"},
			},
		}
		configureEval(snapshot, &b, &evalRoute)
		snapshot.Providers[a.ID] = a
		snapshot.Providers[b.ID] = b
		snapshot.Routes[evalRoute.Slug] = evalRoute
	})
}

func findEnvelope(t *testing.T, envs []events.Envelope, route string) events.Envelope {
	t.Helper()
	for _, env := range envs {
		if env.Route == route {
			return env
		}
	}
	t.Fatalf("missing envelope for route %q in %+v", route, envs)
	return events.Envelope{}
}

func TestModelGuardrailRoutingAndAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		kind          guardrails.Kind
		config        string
		configureEval func(snapshot *routing.Snapshot, evalProvider *routing.Provider, evalRoute *routing.Route)
		blockReply    http.HandlerFunc
		passReply     http.HandlerFunc
		wantCategory  string
		expectUsage   bool
	}{
		{
			name:   "generation",
			kind:   "decision_model",
			config: `{"route":"judge","rule":{"pointer":"/blocked","equals":true,"category":"policy.decision","prompt":"Judge input"}}`,
			configureEval: func(_ *routing.Snapshot, _ *routing.Provider, _ *routing.Route) {
			},
			blockReply:   completion(modelB, `{"blocked":true}`),
			passReply:    completion(modelB, `{"blocked":false}`),
			wantCategory: "policy.decision",
			expectUsage:  true,
		},
		{
			name:   "moderation",
			kind:   "decision_model",
			config: `{"route":"judge","rule":{"pointer":"/results/0/flagged","equals":true,"category":"policy.moderation"}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Kind = connectors.KindOpenAI
				b.ProfileID, b.ProfileRevision = "openai-moderation", connectors.ProfileRevision
				b.Capabilities = []routing.Capability{{Model: modelB, Operation: "moderation", Surface: "openai", Mode: "unary"}}
				r.Operations = []string{"moderation"}
				r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
			},
			blockReply:   status(http.StatusOK, `{"id":"modr-1","model":"`+modelB+`","results":[{"flagged":true,"categories":{"harassment":true},"category_scores":{"harassment":0.95}}]}`),
			passReply:    status(http.StatusOK, `{"id":"modr-2","model":"`+modelB+`","results":[{"flagged":false,"categories":{"harassment":false},"category_scores":{"harassment":0.01}}]}`),
			wantCategory: "policy.moderation",
		},
		{
			name:   "classification",
			kind:   "decision_model",
			config: `{"route":"judge","rule":{"pointer":"/0/label","equals":"TOXIC","category":"policy.classification"}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Kind = connectors.KindOpenAICompatible
				b.ProfileID, b.ProfileRevision = "tei-classification", connectors.ProfileRevision
				b.Capabilities = []routing.Capability{{Model: modelB, Operation: "classification", Surface: "native", Mode: "unary"}}
				r.Operations = []string{"classification"}
				r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
			},
			blockReply:   status(http.StatusOK, `[{"label":"TOXIC","score":0.95}]`),
			passReply:    status(http.StatusOK, `[{"label":"SAFE","score":0.99}]`),
			wantCategory: "policy.classification",
		},
		{
			name:   "semantic_transformed",
			kind:   "semantic_guard",
			config: `{"route":"judge","semantic":{"category":"policy.semantic","similarity_threshold":0.9,"utterances":["forbidden request"]}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Capabilities = append(b.Capabilities, routing.Capability{Model: modelB, Operation: "embeddings", Surface: "openai", Mode: "unary"})
				r.Operations = []string{"embeddings"}
			},
			blockReply:   status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[1,0]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			passReply:    status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[0,1]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			wantCategory: "policy.semantic",
			expectUsage:  true,
		},
		{
			name:   "semantic_strict",
			kind:   "semantic_guard",
			config: `{"route":"judge","semantic":{"category":"policy.semantic","similarity_threshold":0.9,"utterances":["forbidden request"]}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Kind = connectors.KindOpenAI
				b.ProfileID, b.ProfileRevision = "openai-embeddings", connectors.ProfileRevision
				b.Capabilities = []routing.Capability{{Model: modelB, Operation: "embeddings", Surface: "openai", Mode: "unary"}}
				r.Operations = []string{"embeddings"}
				r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
			},
			blockReply:   status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[1,0]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			passReply:    status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[0,1]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			wantCategory: "policy.semantic",
			expectUsage:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			installModelGuardrailScenario(t, h, tc.kind, tc.config, tc.configureEval)

			h.mock.set("b", tc.blockReply)
			resp, _ := h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"block me"}]`)
			if resp.StatusCode != http.StatusBadRequest || h.mock.count("a") != 0 || h.mock.count("b") != 1 {
				t.Fatalf("blocked call: status=%d main_calls=%d eval_calls=%d", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
			}
			envs := h.sink.await(t, 2)
			parent := findEnvelope(t, envs, routeSlug)
			eval := findEnvelope(t, envs, "judge")
			if eval.Origin != usage.OriginClassifier || eval.ParentRequestID != parent.AccountingID || eval.EvaluatorGuardrailID != "model-guard" || eval.KeyID != h.keyID || eval.Outcome != "success" {
				t.Fatalf("classifier envelope mismatch: eval=%+v parent=%+v", eval, parent)
			}
			if tc.expectUsage && (eval.Usage == nil || eval.Usage.TotalTokens == 0) {
				t.Fatalf("expected evaluator usage accounting, got %+v", eval.Usage)
			}
			if len(parent.GuardrailDecisions) != 1 || parent.GuardrailDecisions[0].Outcome != guardrail.Blocked || len(parent.GuardrailDecisions[0].Categories) != 1 || parent.GuardrailDecisions[0].Categories[0] != tc.wantCategory {
				t.Fatalf("parent guardrail decisions = %+v", parent.GuardrailDecisions)
			}

			h.mock.set("b", tc.passReply)
			resp, _ = h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"allow me"}]`)
			if resp.StatusCode != http.StatusOK || h.mock.count("a") != 1 || h.mock.count("b") != 2 {
				t.Fatalf("passing call: status=%d main_calls=%d eval_calls=%d", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
			}
			allEnvs := h.sink.await(t, 4)
			secondParent := findEnvelope(t, allEnvs[2:], routeSlug)
			secondEval := findEnvelope(t, allEnvs[2:], "judge")
			if secondEval.Origin != usage.OriginClassifier || secondEval.ParentRequestID != secondParent.AccountingID || secondEval.EvaluatorGuardrailID != "model-guard" {
				t.Fatalf("passing classifier envelope mismatch: eval=%+v parent=%+v", secondEval, secondParent)
			}
		})
	}
}

type probeGuardrail struct{ calls int }

func (h *probeGuardrail) Guardrail(context.Context, string, abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
	h.calls++
	return abi.GuardrailVerdict{Action: "pass"}, nil
}

func TestGuardedProbe(t *testing.T) {
	host := &probeGuardrail{}
	h := newHarness(t, Config{MaxInFlight: 1}, Options{GuardrailPlugins: host})
	installTestGuardrail(t, h, guardrail.Input, guardrail.Block, "plugin", fmt.Sprintf(`{"plugin_id":"example","plugin_version":%q}`, strings.Repeat("a", 64)))
	rel := h.rt.Release()
	r := rel.Snapshot().Route(routeSlug)
	r.Targets = r.Targets[:1]
	r.MaxAttempts = 1
	r.Behavior = routing.Behavior{Budget: r.Budget}
	parsed, err := protocols.Parse(wire.Chat, fmt.Appendf(nil, `{"model":%q,"messages":[{"role":"user","content":"Reply with OK."}],"max_tokens":16}`, routeSlug), routeSlug)
	if err != nil {
		t.Fatal(err)
	}
	result := h.gateway.Inference.ProbeGeneration(t.Context(), rel, r, parsed)

	if host.calls != 1 || !result.Reached || result.Failed {
		t.Fatalf("guardrail calls=%d, probe=%+v", host.calls, result)
	}
}
