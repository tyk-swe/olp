package interaction

import (
	"errors"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestAssetReferencesRequireExactResolvedPositionAndValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family         wire.Format
		body, path, id string
	}{
		{wire.Chat, `{"messages":[{"content":[{"type":"file","file":{"file_id":"id"}}]}]}`, "/messages/0/content/0/file/file_id", "id"},
		{wire.Responses, `{"input":[{"type":"computer_call_output","output":{"type":"computer_screenshot","file_id":"id"}}]}`, "/input/0/output/file_id", "id"},
		{wire.Responses, `{"tools":[{"type":"file_search","vector_store_ids":["id"]}]}`, "/tools/0/vector_store_ids/0", "id"},
		{wire.Responses, `{"input":[{"type":"input_file","file_id":"id"}]}`, "/input/0/file_id", "id"},
		{wire.Anthropic, `{"messages":[{"content":[{"type":"tool_result","content":[{"type":"document","source":{"type":"file","file_id":"id"}}]}]}]}`, "/messages/0/content/0/content/0/source/file_id", "id"},
		{wire.GeminiStream, `{"contents":[{"parts":[{"fileData":{"fileUri":"gs://bucket/file"}}]}]}`, "/contents/0/parts/0/fileData/fileUri", "gs://bucket/file"},
		{wire.Gemini, `{"contents":[{"parts":[{"fileData":{"fileUri":"files/id"}}]}]}`, "/contents/0/parts/0/fileData/fileUri", "files/id"},
	} {
		doc := interactionDoc(t, tc.body)
		for _, resolved := range []map[string]string{nil, {tc.path: "other"}, {"/wrong": tc.id}} {
			err := checkAssetResources(doc, tc.family, resolved)
			var failure *oif.Incompatibility
			if !errors.As(err, &failure) || failure.Code != "resource_affinity" || failure.Field != tc.path {
				t.Errorf("%s with %v got %#v", tc.path, resolved, err)
			}
		}
		if err := checkAssetResources(doc, tc.family, map[string]string{tc.path: tc.id}); err != nil {
			t.Errorf("resolved %s %v", tc.path, err)
		}
	}
	for family, raw := range map[wire.Format]string{
		wire.Anthropic: `{"messages":[{"content":[{"type":"tool_use","input":{"file_id":"opaque"}}]}]}`,
		wire.Gemini:    `{"contents":[{"parts":[{"fileData":{"fileUri":"https://example.invalid/image"}}]}]}`,
		wire.Responses: `{"input":[{"type":"function_call","arguments":{"file_id":"opaque"}}]}`,
	} {
		if err := checkAssetResources(interactionDoc(t, raw), family, nil); err != nil {
			t.Errorf("%s treated as retained asset", raw)
		}
	}
}

func nativeTemplate(t *testing.T, profile string, limit int) *Template {
	t.Helper()
	provider := connectors.Config{Kind: connectors.KindOpenAI, AuthMode: connectors.AuthAPIKey, ProfileID: profile, ProfileRevision: connectors.ProfileRevision}
	tmpl, err := Compile(Config{Provider: provider, Model: "served", ProviderID: "p", RevisionID: "rev", MaxEventBytes: limit})
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func TestRetainedResponsesRequireServingAndStatePermission(t *testing.T) {
	t.Parallel()
	tmpl := nativeTemplate(t, "openai-responses", 0)
	req := parseWireRequest(t, wire.Responses, "route", `{"model":"route","input":"next","previous_response_id":"prior","background":true}`)
	plain := parseWireRequest(t, wire.Responses, "route", `{"model":"route","input":"first","store":false}`)
	first, err := tmpl.Bind(plain, Context{})
	if err != nil {
		t.Fatal(err)
	}
	serving := first.Serving()
	_, err = tmpl.Bind(req, Context{})
	wantFailure(t, err, "resource_affinity", "resolved_resource_affinity")
	_, err = tmpl.Bind(req, Context{RequiredServing: &serving})
	wantFailure(t, err, "policy_conflict", "provider_state_authorization")
	_, err = tmpl.Bind(req, Context{RequiredServing: &serving, AllowProviderState: true})
	wantFailure(t, err, "state_carrier", "historical_resource_contract")
	ctx := Context{RequiredServing: &serving, AllowProviderState: true, RetainedResponses: true}
	plan, err := tmpl.Bind(req, ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := plan.Obligations()
	if o.Lifetime != "durable" || o.Submission != "queued" || !slices.Contains(o.Effects, "resource_read") || !slices.Contains(o.Effects, "resource_mutation") {
		t.Fatal(o)
	}
	o.Effects[0] = "changed"
	receipt := plan.Receipt()
	receipt.Evidence[0] = "changed"
	receipt.Obligations.Effects[0] = "changed"
	if plan.Receipt().Evidence[0] == "changed" || plan.Obligations().Effects[0] == "changed" {
		t.Fatal("plan mutated through receipt")
	}
	serving.RevisionID = "other"
	_, err = tmpl.Bind(req, ctx)
	wantFailure(t, err, "resource_affinity", "serving_affinity")
}

func TestEventAdmissionChecksDeliveryDialectBoundsAndControl(t *testing.T) {
	t.Parallel()
	const raw = `{"choices":[]}`
	tmpl := nativeTemplate(t, "openai-chat", len(raw))
	stream, err := tmpl.Bind(parseWireRequest(t, wire.Chat, "route", `{"model":"route","messages":[{"role":"user","content":"hi"}],"stream":true}`), Context{})
	if err != nil {
		t.Fatal(err)
	}
	done := oif.ControlEvent(wire.Descriptor(wire.Chat, true), "", "[DONE]", 1)
	for _, event := range []oif.Event{makeEvent(t, wire.Chat, "", raw, 0), done} {
		if err := stream.ValidateEvent(event); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		event       oif.Event
		requirement string
	}{
		{makeEvent(t, wire.Chat, "", raw+" ", 1), "bounded_event_grammar"},
		{makeEvent(t, wire.Chat, "", `{"choices":1}`, 1), "candidate_grammar"},
		{makeEvent(t, wire.Anthropic, "", "{}", 1), "event_dialect"},
		{oif.ControlEvent(wire.Descriptor(wire.Chat, true), "", "other", 1), "control_grammar"},
	} {
		wantFailure(t, stream.ValidateEvent(tc.event), "fidelity_protocol_violation", tc.requirement)
	}
	unary, err := tmpl.Bind(parseWireRequest(t, wire.Chat, "route", `{"model":"route","messages":[{"role":"user","content":"hi"}]}`), Context{})
	if err != nil {
		t.Fatal(err)
	}
	wantFailure(t, unary.ValidateEvent(done), "fidelity_protocol_violation", "admitted_event_contract")
}

func TestToolStreamRejectsInvalidTransitionsBeforePublishing(t *testing.T) {
	t.Parallel()
	req := parseWireRequest(t, wire.Chat, "route", toolRequest)
	plan, err := toolTemplate(t).Bind(req, toolContext(nil))
	if err != nil {
		t.Fatal(err)
	}
	streaming, err := toolTemplate(t).Bind(parseWireRequest(t, wire.Chat, "route", `{"stream":true,`+toolRequest[1:]), toolContext(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.NewToolProjection(0); err == nil {
		t.Fatal("unbounded projection")
	}
	for _, tc := range []struct{ name, body, reason string }{
		{"message_stop", `{"type":"message_stop"}`, "complete_native_terminal"},
		{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"x"}}`, "ordered_block_start"},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{}}`, "active_block"},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, "tool_terminal_correspondence"},
		{"message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":-1}}`, "native_token_count"},
		{"message_stop", `{"type":"message_delta","delta":{}}`, "event_identity"},
	} {
		projection, err := streaming.NewToolProjection(4096)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := projection.Observe(makeEvent(t, wire.Anthropic, "message_start", `{"type":"message_start","message":{"content":[],"usage":{"input_tokens":1}}}`, 0)); err != nil {
			t.Fatal(err)
		}
		frames, err := projection.Observe(makeEvent(t, wire.Anthropic, tc.name, tc.body, 1))
		wantFailure(t, err, "fidelity_protocol_violation", tc.reason)
		if len(frames) > 0 {
			t.Fatal("published invalid event")
		}
	}
}
