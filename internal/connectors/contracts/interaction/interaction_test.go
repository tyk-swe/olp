package interaction

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func parseWireRequest(t *testing.T, family wire.Format, route, body string) *wire.Request {
	t.Helper()
	req, err := protocols.Parse(family, []byte(body), route)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func makeEvent(t *testing.T, format wire.Format, name, body string, seq uint64) oif.Event {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(body), oif.Limits{MaxBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	ev, err := oif.NewEvent(wire.Descriptor(format, true), doc, name, seq)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestNativeIdentityDefaultsExtensionFieldRedactionAndBudgetScopeConflict(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:            connectors.KindOpenAI,
			VendorID:        "openai",
			ProfileID:       "openai-chat",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        "https://api.openai.com/v1",
			OperationDefaults: map[string]connectors.DefaultSet{
				"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{"max_completion_tokens": json.RawMessage("256")}},
			},
		},
		ProviderID: "prov-oai",
		RevisionID: "rev-oai",
		Model:      "gpt-5",
	})
	if err != nil {
		t.Fatalf("Compile openai-chat failed: %v", err)
	}

	req := parseWireRequest(t, wire.Chat, "chat-route", `{"model":"chat-route","messages":[{"role":"user","content":"hi"}],"secret_customer_ext":"v"}`)
	plan, err := tmpl.Bind(req, Context{})
	if err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	var sent map[string]any
	if err := json.Unmarshal(plan.Body(), &sent); err != nil || sent["model"] != "gpt-5" || sent["max_completion_tokens"] != float64(256) {
		t.Fatalf("bound body = %s", plan.Body())
	}
	sawRedacted := false
	for _, d := range plan.Receipt().Dispositions {
		if d.Field == "/secret_customer_ext" {
			t.Fatal("Receipt leaked arbitrary caller extension field name")
		}
		if d.Field == "/$native" {
			sawRedacted = true
		}
	}
	if !sawRedacted {
		t.Fatalf("expected /$native disposition in receipt: %+v", plan.Receipt().Dispositions)
	}

	withNull := parseWireRequest(t, wire.Chat, "chat-route", `{"model":"chat-route","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"max_completion_tokens":null}`)
	native, err := tmpl.Bind(withNull, Context{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(native.Body(), &fields) != nil || string(fields["max_tokens"]) != "32" || string(fields["max_completion_tokens"]) != "null" {
		t.Fatalf("native token controls changed: %s", native.Body())
	}

	conflictReq := parseWireRequest(t, wire.Chat, "chat-route", `{"model":"chat-route","messages":[{"role":"user","content":"hi"}],"max_tokens":100}`)
	var incompatible *oif.Incompatibility
	if _, err := tmpl.Bind(conflictReq, Context{}); !errors.As(err, &incompatible) || incompatible.Code != "reasoning_budget" {
		t.Fatalf("max_tokens + default max_completion_tokens error = %v, want reasoning_budget", err)
	}

	sdkHeaders := http.Header{}
	sdkHeaders.Set("Idempotency-Key", "k1")
	sdkHeaders.Set("OpenAI-Organization", "org-caller")
	bound, err := tmpl.Bind(req, Context{Headers: sdkHeaders})
	if err != nil {
		t.Fatalf("Bind rejected standard SDK headers: %v", err)
	}
	if _, forwarded := bound.Config().SemanticHeaders["Openai-Organization"]; forwarded {
		t.Fatal("Bind forwarded caller OpenAI-Organization header upstream")
	}

	guardedDoc, err := oif.ParseJSON([]byte(`{"model":"gpt-5","reasoning_effort":"high","messages":[{"role":"user","content":[{"type":"text","text":"write file"}]},{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"write_file","arguments":"{\"document\":\"README.md\",\"bytes\":1024}"}}]}]}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckGuardrailCoverage(wire.Chat, guardedDoc); err != nil {
		t.Fatalf("CheckGuardrailCoverage rejected reasoning_effort / tool args: %v", err)
	}
}

func TestStatelessChatToAnthropicMappingAndResultGuard(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:            connectors.KindAnthropic,
			VendorID:        "anthropic",
			ProfileID:       "anthropic-messages",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        "https://api.anthropic.com",
			OperationDefaults: map[string]connectors.DefaultSet{
				"generation": {Dialect: "anthropic-messages", Values: map[string]json.RawMessage{"max_tokens": json.RawMessage("512")}},
			},
		},
		ProviderID: "prov-ant",
		RevisionID: "rev-ant",
		Model:      "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("Compile anthropic-messages failed: %v", err)
	}

	validChat := parseWireRequest(t, wire.Chat, "claude-route", `{"model":"claude-route","messages":[{"role":"user","content":"hello"}]}`)
	plan, err := tmpl.Bind(validChat, Context{})
	if err != nil {
		t.Fatalf("Bind Chat->Anthropic failed: %v", err)
	}
	if plan.Receipt().Class != QualifiedInteraction {
		t.Fatalf("Receipt.Class = %s, want %s", plan.Receipt().Class, QualifiedInteraction)
	}

	assistantPrefill := parseWireRequest(t, wire.Chat, "claude-route", `{"model":"claude-route","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"Sure:"}]}`)
	if _, err := tmpl.Bind(assistantPrefill, Context{}); err == nil {
		t.Fatal("Bind accepted trailing assistant prefill message in stateless text mapping")
	}

	for _, usage := range []string{
		`{"input_tokens":5,"output_tokens":2}`,
		`{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"cache_creation":null,"server_tool_use":null}`,
		`{"input_tokens":5,"output_tokens":2.0}`,
	} {
		body := `{"id":"msg_1","type":"message","role":"assistant","model":"fixture","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","stop_sequence":null,"usage":` + usage + `}`
		completion, err := protocols.Decode(wire.Anthropic, wire.Anthropic, []byte(body), "claude-route", "")
		if err != nil || completion.Usage == nil {
			t.Fatalf("native decode for %s: %v", usage, err)
		}
		if err := plan.ValidateResult(completion.Native); err != nil {
			t.Errorf("ValidateResult rejected valid Anthropic text usage %s: %v", usage, err)
		}
	}

	toolLeakDoc, err := oif.ParseJSON([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"t1","name":"fn","input":{}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":2}}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	toolLeakRes, err := oif.NewResult(wire.Descriptor(wire.Anthropic, false), toolLeakDoc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.ValidateResult(toolLeakRes); err == nil {
		t.Fatal("ValidateResult accepted tool_use block in stateless text contract")
	}
}

func TestToolProjectionWithholdsActionableToolFramesUntilTerminalCompletion(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:            connectors.KindAnthropic,
			VendorID:        "anthropic",
			ProfileID:       "anthropic-messages",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        "https://api.anthropic.com",
			OperationDefaults: map[string]connectors.DefaultSet{
				"generation": {Dialect: "anthropic-messages", Values: map[string]json.RawMessage{"max_tokens": json.RawMessage("1024")}},
			},
		},
		ProviderID: "prov-ant",
		RevisionID: "rev-ant",
		Model:      "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatal(err)
	}

	streamReq := parseWireRequest(t, wire.Chat, "claude-tools", `{"model":"claude-tools","stream":true,"messages":[{"role":"user","content":"call lookup"}],"tools":[{"type":"function","function":{"name":"lookup","description":"find","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]}`)
	plan, err := tmpl.Bind(streamReq, Context{
		ContinuationVersion: ContinuationV1,
		DurableContinuation: true,
		AllowProviderState:  true,
	})
	if err != nil {
		t.Fatalf("Bind tool continuation failed: %v", err)
	}
	if !plan.ToolContinuation() || !slices.Contains(plan.Obligations().Effects, "client_tool_call") {
		t.Fatalf("Obligations = %+v", plan.Obligations())
	}

	proj, err := plan.NewToolProjection(64 << 10)
	if err != nil {
		t.Fatal(err)
	}

	if frames, err := proj.Observe(makeEvent(t, wire.Anthropic, "message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":0,"cache_read_input_tokens":3}}}`, 0)); err != nil || len(frames) != 0 {
		t.Fatalf("message_start = (%d frames, %v)", len(frames), err)
	}
	textFrames, err := proj.Observe(makeEvent(t, wire.Anthropic, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Checking"}}`, 1))
	if err != nil || len(textFrames) != 1 || ContinuationActionable(textFrames[0]) {
		t.Fatalf("pre-tool text block should stream immediately and be non-actionable: (%d, %v)", len(textFrames), err)
	}
	if _, err := proj.Observe(makeEvent(t, wire.Anthropic, "content_block_stop", `{"type":"content_block_stop","index":0}`, 2)); err != nil {
		t.Fatal(err)
	}

	toolStartFrames, err := proj.Observe(makeEvent(t, wire.Anthropic, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`, 3))
	if err != nil || len(toolStartFrames) != 0 {
		t.Fatalf("tool_use start must be withheld until terminal dependency commit: (%d, %v)", len(toolStartFrames), err)
	}
	if _, err := proj.Observe(makeEvent(t, wire.Anthropic, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"olp\"}"}}`, 4)); err != nil {
		t.Fatal(err)
	}
	heldStopFrames, err := proj.Observe(makeEvent(t, wire.Anthropic, "content_block_stop", `{"type":"content_block_stop","index":1}`, 5))
	if err != nil || len(heldStopFrames) != 0 {
		t.Fatalf("tool_use stop must remain withheld until Complete: (%d, %v)", len(heldStopFrames), err)
	}
	if _, err := proj.Observe(makeEvent(t, wire.Anthropic, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":null,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"output_tokens":20}}`, 6)); err != nil {
		t.Fatal(err)
	}
	if _, err := proj.Observe(makeEvent(t, wire.Anthropic, "message_stop", `{"type":"message_stop"}`, 7)); err != nil {
		t.Fatal(err)
	}

	state, delivery, err := proj.Complete(&wire.Completion{
		FinishReason: "tool_calls",
		Usage:        &wire.Usage{InputTokens: 15, OutputTokens: 20, TotalTokens: 35, CachedInputTokens: new(int64(3))},
	}, "cont_handle_1")
	if err != nil {
		t.Fatalf("Complete failed: %v", err)
	}
	if state.Version != ContinuationV1 || !delivery.Stream || len(delivery.Frames) < 4 {
		t.Fatalf("Complete delivery = %+v", delivery)
	}
	var terminal struct {
		OLP struct {
			Usage struct {
				Input  int `json:"input_tokens"`
				Cache  int `json:"cache_read_input_tokens"`
				Output int `json:"output_tokens"`
			} `json:"native_usage"`
		}
	}
	if err := json.Unmarshal(delivery.Frames[len(delivery.Frames)-1], &terminal); err != nil {
		t.Fatal(err)
	}
	if usage := terminal.OLP.Usage; usage.Input != 12 || usage.Cache != 3 || usage.Output != 20 {
		t.Fatalf("native usage lost start counts after null deltas: %+v", usage)
	}
	actionableCount := 0
	for _, f := range delivery.Frames {
		if ContinuationActionable(f) {
			actionableCount++
		}
	}
	if actionableCount != 1 {
		t.Fatalf("expected 1 actionable tool_calls frame in committed delivery, got %d", actionableCount)
	}
}
