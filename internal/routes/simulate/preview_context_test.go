package simulate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestPreviewExplainsWhatConsumesContext(t *testing.T) {
	const private = "private-tool-description"
	snapshot, route := contextPreviewFixture()
	request := func(description string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Search the records."}],
			"tools":[{"type":"function","function":{"name":"search","parameters":{"type":"object","description":%q}}}],"max_completion_tokens":64,"n":3}`,
			route.Slug, description))
	}
	large := explainContextFixture(t, snapshot, route, wire.Chat, request(strings.Repeat(private+" ", 512)), nil)
	small := explainContextFixture(t, snapshot, route, wire.Chat, request("Search filter."), nil)
	for _, leg := range []simulatedLeg{large, small} {
		for _, decision := range leg.Decisions {
			window := decision.ContextWindow
			if window == nil || window.InputBreakdown == nil || decision.EstimatedInputTokens == nil || decision.EstimateProvenance == nil ||
				decision.RequestedOutputTokens == nil || *decision.RequestedOutputTokens != 64 {
				t.Fatalf("missing planning estimates: %+v", decision)
			}
			b := window.InputBreakdown
			input := *decision.EstimatedInputTokens
			if sum := b.Instructions + b.Conversation + b.ToolSchemas + b.ToolCallsResults + b.Media + b.Unclassified; sum != input {
				t.Fatalf("input categories sum to %d, expected %d", sum, input)
			}
			if decision.ContextLength == nil {
				if window.RemainingTokens != nil {
					t.Fatalf("unknown model limit produced headroom: %+v", window)
				}
			} else if window.RemainingTokens == nil || *window.RemainingTokens != *decision.ContextLength-input-64 {
				t.Fatalf("headroom does not use one completion's output bound: %+v", window)
			}
		}
	}
	before, after := decisionWithContextLimit(t, large), decisionWithContextLimit(t, small)
	if before.ContextWindow.InputBreakdown.ToolSchemas <= *before.EstimatedInputTokens/2 ||
		*before.ContextWindow.RemainingTokens >= 0 || *after.ContextWindow.RemainingTokens <= 0 ||
		*after.ContextWindow.RemainingTokens-*before.ContextWindow.RemainingTokens != *before.EstimatedInputTokens-*after.EstimatedInputTokens {
		t.Fatalf("trimming the dominant schemas did not recover headroom: %+v vs %+v", before.ContextWindow, after.ContextWindow)
	}
	body, err := json.Marshal(large)
	if err != nil || bytes.Contains(body, []byte(private)) {
		t.Fatal("the simulation must not echo tool schema contents")
	}
}

func TestPreviewKeepsRequestOutputBoundWithFixedInput(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	id := route.Targets[0].ProviderID
	provider := snapshot.Providers[id]
	provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
	snapshot.Providers[id] = provider
	for _, limit := range []string{"64", "64.0", "6.4e1"} {
		request := json.RawMessage(fmt.Sprintf(`{"model":"review","messages":[{"role":"user","content":"Hello"}],"max_completion_tokens":%s}`, limit))
		decision := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Chat, request, new(int64(2000))))
		window := decision.ContextWindow
		if decision.RequestedOutputTokens == nil || *decision.RequestedOutputTokens != 64 || window == nil ||
			window.RemainingTokens == nil || *window.RemainingTokens != -16 || window.InputBreakdown != nil || decision.EstimateProvenance != nil ||
			decision.Eligible || decision.Reason == nil || *decision.Reason != "context_length_exceeded" {
			t.Errorf("max_completion_tokens=%s should exceed the context limit by 16 tokens: %+v", limit, decision)
		}
	}
}

func TestTransformedPreviewChecksProviderDefaultAgainstContext(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	provider := snapshot.Providers[route.Targets[0].ProviderID]
	provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
	provider.OperationDefaults = map[string]connectors.DefaultSet{
		"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{"max_completion_tokens": json.RawMessage("64")}},
	}
	snapshot.Providers[provider.ID] = provider
	request := json.RawMessage(`{"model":"review","messages":[{"role":"user","content":"Hello"}]}`)
	decision := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Chat, request, new(int64(2000))))
	if decision.Eligible || decision.Reason == nil || *decision.Reason != "context_length_exceeded" ||
		decision.RequestedOutputTokens == nil || *decision.RequestedOutputTokens != 64 {
		t.Fatalf("provider default should exceed the context limit by 16 tokens, got %+v", decision.Decision)
	}
}

func TestPreviewDoesNotClaimUnmeasuredContext(t *testing.T) {
	snapshot, route := contextPreviewFixture()
	retained := json.RawMessage(`{"model":"review","input":"Continue.","previous_response_id":"resp_example"}`)
	decision := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Responses, retained, nil))
	if window := decision.ContextWindow; window == nil || !window.RetainedContextUnknown || window.InputBreakdown == nil || window.RemainingTokens != nil {
		t.Fatalf("a retained request should show inline tokens but unknown headroom: %+v", window)
	}
	inline := json.RawMessage(`{"model":"review","input":"Continue.","previous_response_id":null}`)
	fixed := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Responses, inline, new(int64(0))))
	if window := fixed.ContextWindow; window == nil || window.RetainedContextUnknown || window.InputBreakdown != nil ||
		window.RemainingTokens == nil || *window.RemainingTokens != *fixed.ContextLength || fixed.EstimateProvenance != nil {
		t.Fatalf("a caller estimate has no measured breakdown and no retained context: %+v", window)
	}
	tupleOnly := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Chat, nil, nil))
	if tupleOnly.ContextWindow != nil {
		t.Fatal("tuple-only preview unexpectedly has a generation breakdown")
	}
}

func TestPreviewLeavesHeadroomUnknownForRedactedThinking(t *testing.T) {
	snapshot, route := contextPreviewFixture()
	inline := `{"model":"review","max_tokens":128,"messages":[
		{"role":"user","content":"Continue the analysis."},
		{"role":"assistant","content":[%s{"type":"text","text":"Checking."}]}]}`
	clear := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Anthropic, json.RawMessage(fmt.Sprintf(inline, "")), nil))
	redacted := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Anthropic, json.RawMessage(fmt.Sprintf(inline, `{"type":"redacted_thinking","data":"opaque"},`)), nil))
	if window := clear.ContextWindow; window == nil || window.RetainedContextUnknown || window.RemainingTokens == nil {
		t.Fatalf("inline context should have measurable headroom: %+v", window)
	}
	signed := decisionWithContextLimit(t, explainContextFixture(t, snapshot, route, wire.Anthropic, json.RawMessage(fmt.Sprintf(inline, `{"type":"thinking","thinking":"","signature":"opaque"},`)), nil))
	if signed.ContextWindow == nil || !signed.ContextWindow.RetainedContextUnknown || signed.ContextWindow.RemainingTokens != nil {
		t.Fatalf("signed thinking should leave headroom unknown: %+v", signed.ContextWindow)
	}
	if window := redacted.ContextWindow; window == nil || !window.RetainedContextUnknown || window.InputBreakdown == nil || window.RemainingTokens != nil {
		t.Fatalf("redacted thinking should leave headroom unknown: %+v", window)
	}
}

func contextPreviewFixture() (*routing.Snapshot, routing.Route) {
	id, known, unknown := uuid.NewString(), uuid.NewString(), uuid.NewString()
	capabilities := []routing.Capability{
		{Model: "fixture-model", Operation: "generation", Surface: "openai", Mode: "unary"},
		{Model: "fixture-model", Operation: "generation", Surface: "anthropic", Mode: "unary"},
	}
	target := func(provider string) routing.Target {
		targetID := uuid.NewString()
		return routing.Target{ID: targetID, RoutingID: targetID, ProviderID: provider, ProviderModel: "fixture-model", Weight: 1, Timeout: 1000}
	}
	route := routing.Route{ID: id, RoutingID: id, Slug: "review", MaxAttempts: 2, OverallTimeout: 3000, Operations: []string{"generation"},
		Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}, Targets: []routing.Target{target(known), target(unknown)}}
	return &routing.Snapshot{
		Routes: map[string]routing.Route{route.Slug: route},
		Providers: map[string]routing.Provider{
			known: {
				ID: known, Enabled: true, Capabilities: capabilities,
				Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
				Options:  config.Options[string]{Models: map[string]json.RawMessage{"fixture-model": json.RawMessage(`{"context_length":2048}`)}},
			},
			unknown: {
				ID: unknown, Enabled: true, Capabilities: capabilities,
				Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
			},
		},
	}, route
}

func explainContextFixture(t *testing.T, snapshot *routing.Snapshot, route routing.Route, family wire.Format, request json.RawMessage, fixed *int64) simulatedLeg {
	t.Helper()
	s := NewAPI(&access.Server{}, Config{})
	input := simulationInput{
		Operation: "generation", Request: request,
		simulationOptions: simulationOptions{Surface: family.Surface(), Mode: "unary", Dialect: wire.Descriptor(family, false).Dialect.ID, EstimatedInputTokens: fixed},
	}
	result, err := s.explain(testSimulationState(t), snapshot, route, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Legs) != 1 || len(result.Legs[0].Decisions) != len(route.Targets) {
		t.Fatalf("unexpected simulation result: %+v", result)
	}
	return result.Legs[0]
}

func decisionWithContextLimit(t *testing.T, leg simulatedLeg) inspectedDecision {
	t.Helper()
	index := slices.IndexFunc(leg.Decisions, func(decision inspectedDecision) bool { return decision.ContextLength != nil })
	if index < 0 {
		t.Fatal("fixture produced no decision with a context limit")
	}
	return leg.Decisions[index]
}
