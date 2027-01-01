package usage

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/attribution"
)

func metadataAttempt(ordinal int, providerID string, model string, committed bool) Attempt {
	completedAt := time.Now().UTC()
	usage := AttemptUsage{Evidence: EvidenceFrom(committed, true, false)}
	if committed {
		tokens := int64(7)
		usage.InputTokens = &tokens
	}
	status := 200
	firstByte := int64(3)
	return Attempt{
		ID:            uuid.NewString(),
		Ordinal:       ordinal,
		ProviderID:    providerID,
		UpstreamModel: model,
		StartedAt:     completedAt.Add(-10 * time.Millisecond),
		CompletedAt:   completedAt,
		StatusCode:    &status,
		Committed:     committed,
		LatencyMS:     10,
		FirstByteMS:   &firstByte,
		Usage:         &usage,
	}
}

func metadataEvent() *Event {
	completedAt := time.Now().UTC()
	firstProvider := uuid.NewString()
	finalProvider := uuid.NewString()
	model := "model-b"
	status := 200
	firstByte := int64(18)
	tokens := int64(7)
	return &Event{
		Version:             WireVersion,
		EventID:             uuid.NewString(),
		RequestID:           uuid.NewString(),
		RuntimeGenerationID: uuid.NewString(),
		APIKeyID:            uuid.NewString(),
		ProviderID:          &finalProvider,
		RouteSlug:           "primary",
		UpstreamModel:       &model,
		Operation:           "generation",
		Surface:             "openai",
		RequestStartedAt:    completedAt.Add(-25 * time.Millisecond),
		RequestCompletedAt:  completedAt,
		ObservedAt:          completedAt,
		StatusCode:          &status,
		Committed:           true,
		LatencyMS:           25,
		FirstByteMS:         &firstByte,
		UsageQuantities:     UsageQuantities{InputTokens: &tokens},
		UsageComplete:       true,
		Attempts: []Attempt{
			metadataAttempt(1, firstProvider, "model-a", false),
			metadataAttempt(2, finalProvider, "model-b", true),
		},
	}
}

const (
	populatedEventBytes = `{"training_tokens":5,"storage_byte_seconds":"12.5","cache_token_seconds":"7.25","container_sessions":{"default":2},"cache_result":"miss","evaluator_guardrail_id":"44444444-4444-4444-8444-444444444444","budget_boundary":"project","version":1,"event_id":"11111111-1111-4111-8111-111111111111","request_id":"22222222-2222-4222-8222-222222222222","runtime_generation_id":"33333333-3333-4333-8333-333333333333","end_user_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","api_key_id":"55555555-5555-4555-8555-555555555555","agent_principal_id":"66666666-6666-4666-8666-666666666666","member_principal_id":"77777777-7777-4777-8777-777777777777","delegation_pair_digest":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","attribution":{"team":"core"},"origin":"classifier","parent_request_id":"88888888-8888-4888-8888-888888888888","guardrail_decisions":[{"guardrail_id":"g1","revision":"r1","phase":"input","action":"annotate","outcome":"annotated","categories":["cat.a"],"latency_ms":4}],"budget_group_id":"99999999-9999-4999-8999-999999999999","provider_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","route_slug":"primary","upstream_model":"model-b","operation":"generation","surface":"openai","request_started_at":"2026-01-02T03:04:05.123456789Z","request_completed_at":"2026-01-02T03:04:06Z","observed_at":"2026-01-02T03:04:06Z","status_code":402,"error_class":"budget_exhausted","committed":true,"latency_ms":25,"first_byte_ms":18,"input_tokens":100,"output_tokens":50,"cached_input_tokens":10,"cache_write_input_tokens":6,"cache_write_5m_input_tokens":2,"cache_write_1h_input_tokens":1,"audio_input_tokens":4,"cached_audio_input_tokens":1,"audio_output_tokens":3,"image_input_tokens":2,"cached_image_input_tokens":1,"image_output_tokens":2,"media_units":"1.5","tool_calls":{"web_search":2},"batch":true,"usage_complete":true,"unpriced":true,"payload_captured":true,"attempts":[{"execution":{"dispatch_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","run_id":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","step_id":"dddddddd-dddd-4ddd-8ddd-dddddddddddd","target_id":"eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee","route_revision_id":"ffffffff-ffff-4fff-8fff-ffffffffffff"},"guardrail_decisions":[{"guardrail_id":"g2","revision":"r2","phase":"input","action":"annotate","outcome":"annotated","latency_ms":0}],"routing":{"prompt":{"id":"01010101-0101-4101-8101-010101010101","revision_id":"02020202-0202-4202-8202-020202020202"},"cache":{"result":"hit","currency":"USD","age_seconds":3,"similarity":0.5,"avoided_cost":"1.5","budget_cost":"0.5","budget_charge":"0.25"},"credential_source":"operator","interaction":{"fidelity":"strict","plan_class":"native_identity","upstream_state":"accepted","client_state":"terminal"},"policy":{"kept":["raw"]},"mode":"auto","first_output_ms":9,"streamed_output_tokens":8,"credential_slot_id":"03030303-0303-4303-8303-030303030303","credential_version_id":"04040404-0404-4404-8404-040404040404","provider_revision_id":"05050505-0505-4505-8505-050505050505","pricing_revision_id":"06060606-0606-4606-8606-060606060606","leg":{"route":"fallback-route","revision_id":"07070707-0707-4707-8707-070707070707","via":"fallback"},"selector":"sel-1","retry":1,"budgets":["08080808-0808-4808-8808-080808080808"],"baseline":{"provider_id":"09090909-0909-4909-8909-090909090909","upstream_model":"base","vendor_id":"openai"}},"id":"0a0a0a0a-0a0a-4a0a-8a0a-0a0a0a0a0a0a","ordinal":1,"provider_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","upstream_model":"model-b","started_at":"2026-01-02T03:04:05Z","completed_at":"2026-01-02T03:04:06Z","status_code":402,"error_class":"budget_exhausted","committed":true,"latency_ms":20,"first_byte_ms":15,"usage":{"invocation_count":3,"training_tokens":4,"storage_byte_seconds":"8.5","cache_token_seconds":"2.25","container_sessions":{"1g":1},"deferred":true,"observed":true,"complete":false,"billing_uncertain":true,"input_tokens":100,"output_tokens":50,"cached_input_tokens":10,"cache_write_input_tokens":6,"cache_write_5m_input_tokens":2,"cache_write_1h_input_tokens":1,"audio_input_tokens":4,"cached_audio_input_tokens":1,"audio_output_tokens":3,"image_input_tokens":2,"cached_image_input_tokens":1,"image_output_tokens":2,"media_units":"1.5","tool_calls":{"web_search":2},"batch":true},"estimated_input_tokens":0,"estimate_provenance":"tokenizer","model_family":"gpt-4"}]}`
	minimalEventBytes   = `{"version":1,"event_id":"11111111-1111-4111-8111-111111111111","request_id":"22222222-2222-4222-8222-222222222222","runtime_generation_id":"33333333-3333-4333-8333-333333333333","api_key_id":"","origin":"probe","budget_group_id":null,"provider_id":null,"route_slug":"primary","upstream_model":null,"operation":"generation","surface":"unknown","request_started_at":"2026-01-02T03:04:05.123456789Z","request_completed_at":"2026-01-02T03:04:06Z","observed_at":"2026-01-02T03:04:06Z","status_code":null,"error_class":null,"committed":false,"latency_ms":0,"first_byte_ms":null,"input_tokens":null,"output_tokens":null,"cached_input_tokens":null,"cache_write_input_tokens":null,"cache_write_5m_input_tokens":null,"cache_write_1h_input_tokens":null,"audio_input_tokens":null,"cached_audio_input_tokens":null,"audio_output_tokens":null,"image_input_tokens":null,"cached_image_input_tokens":null,"image_output_tokens":null,"media_units":null,"usage_complete":false,"unpriced":false,"payload_captured":false,"attempts":[]}`
)

func TestEncodedEventBytesAreStable(t *testing.T) {
	for name, want := range map[string]string{"populated": populatedEventBytes, "minimal": minimalEventBytes} {
		t.Run(name, func(t *testing.T) {
			event, err := Decode([]byte(want))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Validate(event); err != nil {
				t.Fatal(err)
			}
			got, err := Encode(event)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Fatalf("encoded bytes changed\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestPayloadOptedOutRoundTripAndValidation(t *testing.T) {
	ev := metadataEvent()
	ev.PayloadOptedOut = true
	raw, err := Encode(ev)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !strings.Contains(string(raw), `"payload_opted_out":true`) {
		t.Fatalf("encoded event missing payload_opted_out: %s", raw)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !decoded.PayloadOptedOut || decoded.PayloadCaptured {
		t.Fatalf("decoded PayloadOptedOut=%v PayloadCaptured=%v, want true/false", decoded.PayloadOptedOut, decoded.PayloadCaptured)
	}
	if _, err := Validate(decoded); err != nil {
		t.Fatalf("Validate opted-out event: %v", err)
	}

	decoded.PayloadCaptured = true
	if _, err := Validate(decoded); err == nil {
		t.Fatal("Validate accepted event with both payload_captured and payload_opted_out true")
	}
}

func TestInconsistentWireEvidenceIsRejected(t *testing.T) {
	const encoded = `"observed":true,"complete":false,"billing_uncertain":true`
	for _, flags := range []string{
		`"observed":false,"complete":false,"billing_uncertain":false`,
		`"observed":false,"complete":true,"billing_uncertain":true`,
		`"observed":true,"complete":true,"billing_uncertain":true`,
	} {
		event, err := Decode([]byte(strings.Replace(populatedEventBytes, encoded, flags, 1)))
		if err == nil {
			_, err = Validate(event)
		}
		if err == nil {
			t.Fatalf("accepted %s", flags)
		}
	}
}

func TestEndUserDigestsAgreeWithAccessPolicy(t *testing.T) {
	for _, tc := range []struct {
		digest string
		valid  bool
	}{
		{strings.Repeat("a", 64), true}, {strings.Repeat("0", 64), true},
		{strings.Repeat("A", 64), false}, {strings.Repeat("a", 63), false},
		{strings.Repeat("a", 65), false}, {strings.Repeat("g", 64), false},
	} {
		event := metadataEvent()
		event.EndUserDigest = tc.digest
		_, validationErr := Validate(event)
		payload, err := Encode(event)
		if err != nil {
			t.Fatal(err)
		}
		decoded, decodeErr := Decode(payload)
		if attribution.ValidEndUserDigest(tc.digest) != tc.valid || (validationErr == nil) != tc.valid || (decodeErr == nil) != tc.valid {
			t.Errorf("digest %q, access valid %v, validation error %v, decode error %v", tc.digest, attribution.ValidEndUserDigest(tc.digest), validationErr, decodeErr)
		}
		if decodeErr == nil && decoded.EndUserDigest != tc.digest {
			t.Errorf("digest %q decoded as %q", tc.digest, decoded.EndUserDigest)
		}
	}
}

func TestDecodeRejectsMalformedFields(t *testing.T) {
	base := metadataEvent()
	payload, err := Encode(base)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err = json.Unmarshal(payload, &envelope); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(map[string]json.RawMessage)
	}{
		{"missing event id", func(m map[string]json.RawMessage) { delete(m, "event_id") }},
		{"null event id", func(m map[string]json.RawMessage) { m["event_id"] = json.RawMessage(`null`) }},
		{"event id is not a uuid", func(m map[string]json.RawMessage) {
			m["event_id"] = json.RawMessage(`"not-a-uuid"`)
		}},
		{"missing attempts", func(m map[string]json.RawMessage) { delete(m, "attempts") }},
		{"null attempts", func(m map[string]json.RawMessage) { m["attempts"] = json.RawMessage(`null`) }},
		{"missing committed", func(m map[string]json.RawMessage) { delete(m, "committed") }},
		{"missing route slug", func(m map[string]json.RawMessage) { delete(m, "route_slug") }},
		{"unknown operation", func(m map[string]json.RawMessage) {
			m["operation"] = json.RawMessage(`"chat"`)
		}},
		{"unknown surface", func(m map[string]json.RawMessage) {
			m["surface"] = json.RawMessage(`"vertex"`)
		}},
		{"unknown budget boundary", func(m map[string]json.RawMessage) {
			m["error_class"] = json.RawMessage(`"budget_exhausted"`)
			m["budget_boundary"] = json.RawMessage(`"unknown"`)
		}},
		{"budget boundary without budget refusal", func(m map[string]json.RawMessage) {
			m["budget_boundary"] = json.RawMessage(`"api_key"`)
		}},
		{"negative latency", func(m map[string]json.RawMessage) {
			m["latency_ms"] = json.RawMessage(`-1`)
		}},
		{"fractional latency", func(m map[string]json.RawMessage) {
			m["latency_ms"] = json.RawMessage(`1.5`)
		}},
		{"negative status", func(m map[string]json.RawMessage) {
			m["status_code"] = json.RawMessage(`-200`)
		}},
		{"status above the wire width", func(m map[string]json.RawMessage) {
			m["status_code"] = json.RawMessage(`70000`)
		}},
		{"timestamp is not rfc3339", func(m map[string]json.RawMessage) {
			m["observed_at"] = json.RawMessage(`"yesterday"`)
		}},
		{"media units is a number", func(m map[string]json.RawMessage) {
			m["media_units"] = json.RawMessage(`1.5`)
		}},
		{"media units is not a decimal", func(m map[string]json.RawMessage) {
			m["media_units"] = json.RawMessage(`"1.5e3"`)
		}},
		{"media units exceed the stored precision", func(m map[string]json.RawMessage) {
			m["media_units"] = json.RawMessage(`"1234567890123456789"`)
		}},
		{"attempt is missing its ordinal", func(m map[string]json.RawMessage) {
			m["attempts"] = json.RawMessage(`[{"id":"` + uuid.NewString() + `"}]`)
		}},
		{"attempt usage is missing a flag", func(m map[string]json.RawMessage) {
			var attempts []map[string]json.RawMessage
			if err := json.Unmarshal(m["attempts"], &attempts); err != nil {
				t.Fatalf("unmarshal attempts: %v", err)
			}
			attempts[0]["usage"] = json.RawMessage(`{"observed":true,"complete":true}`)
			m["attempts"] = marshalForTest(t, attempts)
		}},
		{"routing without a provider revision", func(m map[string]json.RawMessage) {
			var attempts []map[string]json.RawMessage
			if err := json.Unmarshal(m["attempts"], &attempts); err != nil {
				t.Fatalf("unmarshal attempts: %v", err)
			}
			attempts[0]["routing"] = json.RawMessage(`{"mode":"unary"}`)
			m["attempts"] = marshalForTest(t, attempts)
		}},
		{"estimate is a string", withAttemptFields(t, map[string]string{
			"estimated_input_tokens": `"12"`, "estimate_provenance": `"tokenizer"`})},
		{"estimate is fractional", withAttemptFields(t, map[string]string{
			"estimated_input_tokens": `1.5`, "estimate_provenance": `"tokenizer"`})},
		{"estimate is negative", withAttemptFields(t, map[string]string{
			"estimated_input_tokens": `-1`, "estimate_provenance": `"tokenizer"`})},
		{"estimate without provenance", withAttemptFields(t, map[string]string{
			"estimated_input_tokens": `12`})},
		{"provenance without estimate", withAttemptFields(t, map[string]string{
			"estimate_provenance": `"heuristic"`})},
		{"provenance is unknown", withAttemptFields(t, map[string]string{
			"estimated_input_tokens": `12`, "estimate_provenance": `"guess"`})},
		{"provenance is a number", withAttemptFields(t, map[string]string{
			"estimated_input_tokens": `12`, "estimate_provenance": `1`})},
		{"model family is malformed", withAttemptFields(t, map[string]string{
			"model_family": `"Not A Family"`})},
		{"model family is a number", withAttemptFields(t, map[string]string{
			"model_family": `7`})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := make(map[string]json.RawMessage, len(envelope))
			maps.Copy(candidate, envelope)
			tc.mutate(candidate)
			event, err := Decode(marshalForTest(t, candidate))
			if err == nil {
				t.Fatalf("accepted %s (event %+v)", tc.name, event)
			}
			if errors.Is(err, ErrInvalidEvent) {
				t.Error("a malformed payload must not read as an invalid event")
			}
		})
	}
}

func TestBudgetBoundarySurvivesUsageEvent(t *testing.T) {
	now := time.Now().UTC()
	status := 429
	code := "budget_exhausted"
	for _, boundary := range []string{"api_key", "budget_group", "key_route", "key_end_user", "project_end_user", "attribution", "project", "organization", "installation"} {
		t.Run(boundary, func(t *testing.T) {
			event := &Event{
				EventID: uuid.NewString(), RequestID: uuid.NewString(), RuntimeGenerationID: uuid.NewString(), APIKeyID: uuid.NewString(),
				RouteSlug: "primary", Operation: "generation", Surface: "openai",
				RequestStartedAt: now, RequestCompletedAt: now, ObservedAt: now,
				StatusCode: &status, ErrorClass: &code, BudgetBoundary: boundary,
			}
			payload, err := Encode(event)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			decoded, err := Decode(payload)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if _, err := Validate(decoded); err != nil {
				t.Fatalf("validate: %v", err)
			}
			if decoded.BudgetBoundary != boundary {
				t.Fatalf("budget boundary = %q, want %q", decoded.BudgetBoundary, boundary)
			}
		})
	}
}

func withAttemptFields(t *testing.T, fields map[string]string) func(map[string]json.RawMessage) {
	t.Helper()
	return func(m map[string]json.RawMessage) {
		var attempts []map[string]json.RawMessage
		if err := json.Unmarshal(m["attempts"], &attempts); err != nil {
			t.Fatalf("unmarshal attempts: %v", err)
		}
		for key, value := range fields {
			attempts[0][key] = json.RawMessage(value)
		}
		m["attempts"] = marshalForTest(t, attempts)
	}
}

func marshalForTest(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return encoded
}

func TestDecodeAcceptsPassthroughOperation(t *testing.T) {
	event := metadataEvent()
	event.Operation = "passthrough"
	payload, err := Encode(event)
	if err != nil {
		t.Fatalf("encode passthrough: %v", err)
	}
	decoded, err := Decode(payload)
	if err != nil || decoded.Operation != "passthrough" {
		t.Fatalf("decode passthrough: event=%v err=%v", decoded, err)
	}
	if !ValidOperation("passthrough") {
		t.Fatal("pricing vocabulary rejects passthrough")
	}
}

func TestDecodeAcceptsRetainedOperations(t *testing.T) {
	for _, operation := range []string{"fine_tuning", "vector_store", "retrieval", "conversation", "container", "eval", "skill", "context_cache"} {
		event := metadataEvent()
		event.Operation = operation
		payload, err := Encode(event)
		if err != nil {
			t.Fatalf("encode %s: %v", operation, err)
		}
		decoded, err := Decode(payload)
		if err != nil || decoded.Operation != operation {
			t.Fatalf("decode %s: event=%v err=%v", operation, decoded, err)
		}
		if !ValidOperation(operation) {
			t.Fatalf("pricing vocabulary rejects %s", operation)
		}
	}
}

func TestDecodeAcceptsUnpricedOperations(t *testing.T) {
	for _, operation := range []string{"file", "guardrail"} {
		t.Run(operation, func(t *testing.T) {
			event := metadataEvent()
			event.Operation = operation
			payload, err := Encode(event)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := Decode(payload)
			if err != nil || decoded.Operation != operation {
				t.Fatalf("decode %s: event=%v err=%v", operation, decoded, err)
			}
		})
	}
}

func TestPromptAttributionOnAttempts(t *testing.T) {
	base, encodeErr := Encode(metadataEvent())
	if encodeErr != nil {
		t.Fatal(encodeErr)
	}
	promptID, revisionID, providerRevisionID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	payload := func(prompt string) []byte {
		routing := `"attempts":[{"routing":{"provider_revision_id":"` + providerRevisionID + `","prompt":` + prompt + `},`
		return []byte(strings.Replace(string(base), `"attempts":[{`, routing, 1))
	}
	decoded, decodeErr := Decode(payload(`{"id":"` + promptID + `","revision_id":"` + revisionID + `"}`))
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if _, err := Validate(decoded); err != nil {
		t.Fatal(err)
	}
	prompt := decoded.Attempts[0].Routing.Prompt
	if prompt.ID != promptID || prompt.RevisionID != revisionID {
		t.Fatalf("prompt attribution did not survive decoding: %+v", prompt)
	}
	for name, invalid := range map[string]string{
		"invalid prompt":   `{"id":"bad","revision_id":"` + revisionID + `"}`,
		"invalid revision": `{"id":"` + promptID + `","revision_id":"bad"}`,
		"missing revision": `{"id":"` + promptID + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(payload(invalid)); err == nil {
				t.Fatal("invalid prompt attribution accepted")
			}
		})
	}
}

func TestAccountingEventPreservesUsageEvidence(t *testing.T) {
	for _, state := range []struct{ observed, complete, uncertain bool }{
		{false, true, false}, {false, false, true}, {true, false, false}, {true, false, true}, {true, true, false},
	} {
		for _, deferred := range []bool{false, true} {
			event := metadataEvent()
			event.ProviderID, event.UpstreamModel = nil, nil
			event.Committed = false
			event.Attempts[0].Usage = &AttemptUsage{Evidence: EvidenceFrom(state.observed, state.complete, state.uncertain), Deferred: deferred}
			accepted, err := NewAccountingEvent(event)
			if err != nil {
				t.Fatalf("state %+v deferred %v: %v", state, deferred, err)
			}
			recorded := accepted.Validated().Attempts[0].Usage
			if recorded.Evidence.Observed() != state.observed || recorded.Evidence.Complete() != state.complete || recorded.Evidence.Uncertain() != state.uncertain || recorded.Deferred != deferred {
				t.Fatalf("accounting changed evidence %+v deferred %v to %+v", state, deferred, recorded)
			}
			final := event.Attempts[len(event.Attempts)-1]
			if *accepted.Event().ProviderID != final.ProviderID || *accepted.Event().UpstreamModel != final.UpstreamModel || accepted.Event().Committed != final.Committed {
				t.Fatal("accounting request did not derive its final attempt")
			}
		}
	}
}

func TestExternalLogEventRoundTripAndValidation(t *testing.T) {
	completedAt := time.Now().UTC().Truncate(time.Millisecond)
	status := 200
	inTokens := int64(42)
	outTokens := int64(17)
	model := "gpt-4o-mini"
	mode := "unary"

	for _, tc := range []struct {
		name       string
		providerID string
		revisionID string
	}{
		{name: "unconfigured provider", providerID: "", revisionID: ""},
		{name: "matched provider", providerID: uuid.NewString(), revisionID: uuid.NewString()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqProvider *string
			if tc.providerID != "" {
				p := tc.providerID
				reqProvider = &p
			}
			ev := &Event{
				Version:             WireVersion,
				EventID:             uuid.NewString(),
				RequestID:           uuid.NewString(),
				RuntimeGenerationID: uuid.NewString(),
				APIKeyID:            uuid.NewString(),
				Origin:              OriginExternalLog,
				ProviderID:          reqProvider,
				RouteSlug:           "external/openai",
				UpstreamModel:       &model,
				Operation:           "generation",
				Surface:             "openai",
				RequestStartedAt:    completedAt.Add(-120 * time.Millisecond),
				RequestCompletedAt:  completedAt,
				ObservedAt:          completedAt,
				StatusCode:          &status,
				Committed:           true,
				LatencyMS:           120,
				UsageQuantities:     UsageQuantities{InputTokens: &inTokens, OutputTokens: &outTokens},
				UsageComplete:       true,
				Unpriced:            tc.providerID == "",
				Attempts: []Attempt{
					{
						ID:            uuid.NewString(),
						Ordinal:       1,
						ProviderID:    tc.providerID,
						UpstreamModel: model,
						StartedAt:     completedAt.Add(-120 * time.Millisecond),
						CompletedAt:   completedAt,
						StatusCode:    &status,
						Committed:     true,
						LatencyMS:     120,
						Usage: &AttemptUsage{
							Evidence:        EvidenceFrom(true, true, false),
							UsageQuantities: UsageQuantities{InputTokens: &inTokens, OutputTokens: &outTokens},
						},
						Routing: &Routing{
							Mode:               &mode,
							ProviderRevisionID: tc.revisionID,
							CredentialSource:   "caller",
							BudgetExempt:       true,
						},
					},
				},
			}
			encoded, err := Encode(ev)
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if _, err := Validate(decoded); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if _, err := NewAccountingEvent(ev); err != nil {
				t.Fatalf("NewAccountingEvent: %v", err)
			}
			if decoded.Origin != OriginExternalLog {
				t.Fatalf("Origin = %q, want %q", decoded.Origin, OriginExternalLog)
			}
			if tc.providerID == "" && (decoded.ProviderID != nil || decoded.Attempts[0].ProviderID != "") {
				t.Fatalf("expected empty provider_id, got req=%v attempt=%q", decoded.ProviderID, decoded.Attempts[0].ProviderID)
			}
			if tc.providerID != "" && (decoded.ProviderID == nil || *decoded.ProviderID != tc.providerID || decoded.Attempts[0].ProviderID != tc.providerID) {
				t.Fatalf("provider_id mismatch: req=%v attempt=%q", decoded.ProviderID, decoded.Attempts[0].ProviderID)
			}
			if !decoded.Attempts[0].Routing.BudgetExempt {
				t.Fatal("expected BudgetExempt=true")
			}
		})
	}
}
