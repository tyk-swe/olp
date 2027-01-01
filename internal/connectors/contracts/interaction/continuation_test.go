package interaction

import (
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

func newThinkingProjection(t *testing.T) (*ToolProjection, func(name, payload string) ([][]byte, error)) {
	t.Helper()
	streamReq := strings.Replace(toolRequest, `"model":"route",`, `"model":"route","stream":true,`, 1)
	plan, err := toolTemplate(t).Bind(parseWireRequest(t, wire.Chat, "route", streamReq), toolContext(nil))
	if err != nil {
		t.Fatal(err)
	}
	proj, err := plan.NewToolProjection(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	seq := uint64(0)
	observe := func(name, payload string) ([][]byte, error) {
		doc, err := oif.ParseJSON([]byte(payload), oif.Limits{MaxBytes: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		event, err := oif.NewEvent(wire.Descriptor(wire.Anthropic, true), doc, name, seq)
		seq++
		if err != nil {
			t.Fatal(err)
		}
		return proj.Observe(event)
	}
	if _, err := observe("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"served","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`); err != nil {
		t.Fatal(err)
	}
	return proj, observe
}

func TestToolProjectionThinkingSignature(t *testing.T) {
	t.Parallel()

	t.Run("omitted start signature with signature_delta", func(t *testing.T) {
		t.Parallel()
		proj, observe := newThinkingProjection(t)
		events := [][2]string{
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1"}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_abc"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`},
			{"message_stop", `{"type":"message_stop"}`},
		}
		for _, ev := range events {
			if _, err := observe(ev[0], ev[1]); err != nil {
				t.Fatalf("event %s failed: %v", ev[0], err)
			}
		}
		state, _, err := proj.Complete(&wire.Completion{
			FinishReason: "stop",
			Usage:        &wire.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
		}, "handle_1")
		if err != nil {
			t.Fatalf("Complete failed: %v", err)
		}
		var blocks []struct {
			Type      string `json:"type"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		}
		if err := json.Unmarshal(state.Blocks, &blocks); err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 1 || blocks[0].Type != "thinking" || blocks[0].Thinking != "step 1" || blocks[0].Signature != "sig_abc" {
			t.Fatalf("unexpected reconstructed blocks: %s", state.Blocks)
		}
	})

	t.Run("inline string signature on start", func(t *testing.T) {
		t.Parallel()
		proj, observe := newThinkingProjection(t)
		events := [][2]string{
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"plan","signature":"sig_inline"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`},
			{"message_stop", `{"type":"message_stop"}`},
		}
		for _, ev := range events {
			if _, err := observe(ev[0], ev[1]); err != nil {
				t.Fatalf("event %s failed: %v", ev[0], err)
			}
		}
		state, _, err := proj.Complete(&wire.Completion{
			FinishReason: "stop",
			Usage:        &wire.Usage{InputTokens: 10, OutputTokens: 3, TotalTokens: 13},
		}, "handle_2")
		if err != nil {
			t.Fatalf("Complete failed: %v", err)
		}
		var blocks []struct {
			Type      string `json:"type"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		}
		if err := json.Unmarshal(state.Blocks, &blocks); err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 1 || blocks[0].Type != "thinking" || blocks[0].Thinking != "plan" || blocks[0].Signature != "sig_inline" {
			t.Fatalf("unexpected reconstructed blocks: %s", state.Blocks)
		}
	})

	t.Run("non-string start signature rejected", func(t *testing.T) {
		t.Parallel()
		for _, sig := range []string{"null", "123", "true", "{}", "[]"} {
			_, observe := newThinkingProjection(t)
			_, err := observe("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":`+sig+`}}`)
			wantFailure(t, err, "fidelity_protocol_violation", "thinking_block")
		}
	})

	t.Run("stop without any signature rejected", func(t *testing.T) {
		t.Parallel()
		_, observe := newThinkingProjection(t)
		if _, err := observe("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`); err != nil {
			t.Fatalf("start failed: %v", err)
		}
		if _, err := observe("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`); err != nil {
			t.Fatalf("delta failed: %v", err)
		}
		_, err := observe("content_block_stop", `{"type":"content_block_stop","index":0}`)
		wantFailure(t, err, "fidelity_protocol_violation", "complete_native_signature")
	})
}
