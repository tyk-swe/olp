package interaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func toolTemplate(t *testing.T) *Template {
	t.Helper()
	provider := connectors.Config{
		Kind:              connectors.KindAnthropic,
		AuthMode:          connectors.AuthAPIKey,
		ProfileID:         "anthropic-messages",
		ProfileRevision:   connectors.ProfileRevision,
		OperationDefaults: map[string]connectors.DefaultSet{"generation": {Dialect: "anthropic-messages", Values: map[string]json.RawMessage{"max_tokens": []byte("256")}}},
	}
	tmpl, err := Compile(Config{Provider: provider, Model: "served"})
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func interactionDoc(t *testing.T, raw string) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func wantFailure(t *testing.T, err error, code, requirement string) {
	t.Helper()
	var failure *oif.Incompatibility
	if !errors.As(err, &failure) || failure.Code != code || failure.Requirement != requirement {
		t.Errorf("expected %s/%s, got %#v", code, requirement, err)
	}
}

const toolRequest = `{"model":"route","tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","minimum":1.00}}}],"messages":[{"role":"user","content":"find"}]}`

func toolContext(prior *Continuation) Context {
	return Context{AllowProviderState: true, DurableContinuation: true, ContinuationVersion: ContinuationV1, Continuation: prior}
}

func nativeCompletion(t *testing.T, blocks, finish string) *wire.Completion {
	t.Helper()
	raw := `{"id":"msg","type":"message","role":"assistant","model":"served",
        "content":` + blocks + `,"stop_reason":"` + finish + `","stop_sequence":null,
        "usage":{"input_tokens":2,"output_tokens":3}}`
	result, err := oif.NewResult(wire.Descriptor(wire.Anthropic, false), interactionDoc(t, raw), oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return &wire.Completion{Native: result, Usage: &wire.Usage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5}, FinishReason: "stop"}
}

func TestToolContractPreservesStrictness(t *testing.T) {
	t.Parallel()
	tmpl := toolTemplate(t)
	for _, value := range []string{"true", "false", `"true"`} {
		body := strings.Replace(toolRequest, `"parameters":`, `"strict":`+value+`,"parameters":`, 1)
		plan, err := tmpl.Bind(parseWireRequest(t, wire.Chat, "route", body), toolContext(nil))
		if value == `"true"` {
			wantFailure(t, err, "state_carrier", "exact_function_schema")
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := plan.Prepared().Document().Lookup("/tools/0/strict"); !ok || got.Raw() != value {
			t.Errorf("strict = %s, want %s", got.Raw(), value)
		}
	}
}

func TestParallelToolContinuationRestoresSignedBlocksAndOrderedResults(t *testing.T) {
	t.Parallel()
	tmpl := toolTemplate(t)
	bind := func(raw string, state *Continuation) (*Plan, error) {
		return tmpl.Bind(parseWireRequest(t, wire.Chat, "route", raw), toolContext(state))
	}
	first, err := bind(toolRequest, nil)
	if err != nil {
		t.Fatal(err)
	}
	const blocks = `[{"type":"thinking","thinking":"plan","signature":"opaque-signature"},{"type":"tool_use","id":"a","name":"lookup","input":{"n":9007199254740993}},{"type":"tool_use","id":"b","name":"lookup","input":{}}]`
	state, delivery, err := first.ProjectUnary(nativeCompletion(t, blocks, "tool_use"), "handle", 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	delivered := interactionDoc(t, string(delivery.Body))
	msg, ok := delivered.Lookup("/choices/0/message")
	handle, _ := delivered.Lookup("/olp/handle")
	if !ok || !SameSource(msg.Bytes(), state.Assistant) || handle.Raw() != `"handle"` || bytes.Contains(delivery.Body, []byte("opaque-signature")) {
		t.Fatalf("unexpected delivery %s", delivery.Body)
	}
	const a = `{"role":"tool","tool_call_id":"a","content":"first"}`
	const b = `{"role":"tool","tool_call_id":"b","content":"second"}`
	prefix := strings.Replace(strings.TrimSuffix(toolRequest, "]}"), `"role":"user","content":"find"`, `"content":"f\u0069nd","role":"user"`, 1) + "," + msg.Raw() + ","
	next := prefix + a + "," + b + "]}"
	second, err := bind(next, state)
	if err != nil {
		t.Fatal(err)
	}
	native := second.Prepared().Document()
	restored, _ := native.Lookup("/messages/1/content")
	if !SameSource(restored.Bytes(), []byte(blocks)) {
		t.Fatalf("restored native history %s", native.Raw())
	}
	for path, want := range map[string]string{
		"/messages/2/role":                  `"user"`,
		"/messages/2/content/0/tool_use_id": `"a"`,
		"/messages/2/content/1/tool_use_id": `"b"`,
		"/messages/2/content/1/content":     `"second"`,
		"/tools/0/input_schema/minimum":     "1.00",
		"/max_tokens":                       "256",
	} {
		if got, ok := native.Lookup(path); !ok || got.Raw() != want {
			t.Errorf("%s got %s", path, got.Raw())
		}
	}
	for raw, reason := range map[string]string{
		prefix + b + "," + a + "]}":                                      "ordered_tool_result_correspondence",
		prefix + a + "]}":                                                "complete_parallel_tool_results",
		strings.Replace(next, "1.00", "1.0", 1):                          "unchanged_continuation_controls",
		strings.Replace(next, `f\u0069nd`, "edited", 1):                  "unchanged_corresponding_history",
		strings.Replace(next, "9007199254740993", "9007199254740992", 1): "unchanged_assistant_correspondence",
	} {
		_, err := bind(raw, state)
		wantFailure(t, err, "state_carrier", reason)
	}
	follow, _, err := second.ProjectUnary(nativeCompletion(t, `[{"type":"text","text":"done"}]`, "end_turn"), "handle2", 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	third, err := bind(strings.TrimSuffix(next, "]}")+","+string(follow.Assistant)+`,{"role":"user","content":"again"}],"stream":true}`, follow)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := third.Prepared().Document().Lookup("/messages/4/content"); !ok || got.Raw() != `"again"` || third.Obligations().Delivery != "incremental" {
		t.Fatalf("third turn %s", third.Body())
	}
}

func TestContinuationRequiresAuthorityAndCompleteDependencies(t *testing.T) {
	t.Parallel()
	tmpl := toolTemplate(t)
	req := parseWireRequest(t, wire.Chat, "route", toolRequest)
	for _, tc := range []struct {
		ctx          Context
		code, reason string
	}{
		{Context{ContinuationVersion: "other"}, "state_carrier", "qualified_continuation_version"},
		{Context{ContinuationVersion: ContinuationV1}, "state_carrier", "encrypted_continuation_authority"},
		{Context{ContinuationVersion: ContinuationV1, DurableContinuation: true}, "policy_conflict", "allow_provider_state"},
		{toolContext(&Continuation{Version: "other"}), "state_carrier", "historical_contract_version"},
	} {
		_, err := tmpl.Bind(req, tc.ctx)
		wantFailure(t, err, tc.code, tc.reason)
	}
	plan, err := tmpl.Bind(req, toolContext(nil))
	if err != nil {
		t.Fatal(err)
	}
	const call = `{"type":"tool_use","name":"lookup","input":{},"id":"a"}`
	for _, tc := range []struct{ blocks, finish, handle, reason string }{
		{"[" + call + "," + call + "]", "tool_use", "h", "unique_tool_identity"},
		{strings.Replace("["+call+"]", "lookup", "other", 1), "tool_use", "h", "declared_tool_correspondence"},
		{"[" + call + "]", "end_turn", "h", "tool_terminal_correspondence"},
		{"[" + call + "]", "tool_use", "", "complete_recoverable_result"},
		{`[{"type":"thinking","thinking":"text","signature":""}]`, "end_turn", "h", "complete_native_signature"},
	} {
		state, delivery, err := plan.ProjectUnary(nativeCompletion(t, tc.blocks, tc.finish), tc.handle, 64<<10)
		wantFailure(t, err, "fidelity_protocol_violation", tc.reason)
		if state != nil || len(delivery.Body) != 0 || len(delivery.Frames) != 0 {
			t.Fatal("published incomplete dependency")
		}
	}
}
