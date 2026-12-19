package playground

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestPlaygroundValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields string
		stream       bool
		field        string
	}{
		{"limits", `"input":"ok","temperature":2,"max_output_tokens":1048576`, false, ""},
		{"temperature", `"input":"ok","temperature":-0.1`, false, "temperature"},
		{"token floor", `"input":"ok","max_output_tokens":0`, false, "max_output_tokens"},
		{"token ceiling", `"input":"ok","max_output_tokens":1048577`, false, "max_output_tokens"},
		{"raw with options", `"request":{},"temperature":0`, false, "request"},
		{"tool schema", `"input":"ok","tools":[{"name":"search"}]`, false, "tools"},
		{"format name", `"input":"ok","response_format":{"type":"json_schema","schema":{}}`, false, "response_format"},
		{"unsupported operation", `"operation":"images","request":{}`, false, "operation"},
		{"raw required", `"input":"ok","operation":"rerank"`, false, "operation"},
		{"wrong surface", `"request":{},"operation":"embeddings","surface":"gemini"`, false, "surface"},
		{"token count", `"request":{},"operation":"token_count","surface":"anthropic"`, false, ""},
		{"missing stream", `"input":"ok"`, true, "stream"},
		{"wrong endpoint", `"input":"ok","stream":true`, false, "stream"},
		{"stream mode", `"request":{},"stream":true,"operation":"moderation"`, true, "operation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var in request
			if err := json.Unmarshal([]byte(`{"model":"route",`+tc.fields+`}`), &in); err != nil {
				t.Fatal(err)
			}
			err := in.validate(tc.stream)
			if tc.field == "" && err == nil {
				return
			}
			if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != tc.field || tc.field == "" {
				t.Fatalf("validation %v want field %q", err, tc.field)
			}
		})
	}
}

func TestRawPlaygroundBindsRouteAndMode(t *testing.T) {
	t.Parallel()
	in := request{Model: "local", Request: json.RawMessage(`{"model":"foreign","stream":false,"messages":[{"role":"user","content":"hi"}]}`)}
	parsed, err := in.parse("generation", "streaming", nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := parsed.Request.Document()
	if string(doc["model"]) != `"local"` || string(doc["stream"]) != "true" || !strings.Contains(string(doc["messages"]), "hi") {
		t.Fatalf("bound request %s", doc)
	}
}

func TestRoutingEvidenceMatchesAttemptAndSlot(t *testing.T) {
	t.Parallel()
	observed := time.Unix(456, 0)
	trail := kernel.MemberTrail{
		Facts: []events.AttemptFact{{TargetID: "retry", SlotID: "second", Ordinal: 2, Class: kernel.ClassSuccess}},
		Decisions: []routing.Decision{
			{TargetID: "retry", CredentialSlotID: new("first"), MetadataObservedAt: new(time.Unix(123, 0))},
			{TargetID: "other", CredentialSlotID: new("second")},
			{TargetID: "retry", CredentialSlotID: new("second"), MetadataObservedAt: &observed},
		},
		Attempts: []routing.Attempt{{TargetID: "other", Priority: 1}, {TargetID: "retry", Priority: 3}},
	}
	raw, err := json.Marshal(routingEvidence(trail))
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Slot              string    `json:"credential_slot_id"`
		Observed          time.Time `json:"metadata_observed_at"`
		Priority, Attempt int
		Reason            string
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 {
		t.Fatalf("evidence %s err %v", raw, err)
	}
	if rows[0].Slot != "second" || !rows[0].Observed.Equal(observed) || rows[0].Priority != 3 || rows[0].Attempt != 2 || rows[0].Reason != kernel.ClassSuccess {
		t.Fatalf("evidence %s", raw)
	}
}
