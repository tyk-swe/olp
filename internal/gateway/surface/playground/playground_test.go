package playground

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestPlaygroundStructuredOutputPreservesLargeInteger(t *testing.T) {
	t.Parallel()
	const exact = `{"count":9007199254740993}`
	in := request{ResponseFormat: &format{Type: "json_object"}}
	for _, test := range []struct{ text, structured string }{
		{exact, exact},
		{`{"count":0,"count":9007199254740993}`, exact},
		{exact + ` {"extra":true}`, ""},
	} {
		body, err := json.Marshal(response(kernel.MemberTrail{Route: "team-chat"}, &wire.Completion{OutputText: test.text}, in))
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Text       string          `json:"output_text"`
			Structured json.RawMessage `json:"structured_output"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			t.Fatal(err)
		}
		if response.Text != test.text || string(response.Structured) != test.structured {
			t.Fatalf("unexpected Playground result for %q: %s", test.text, body)
		}
	}
}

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

type streamRecorder struct{ *httptest.ResponseRecorder }

func (streamRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestStreamTerminalEventSurvivesFrameBudget(t *testing.T) {
	t.Parallel()
	const frame = "one\n\nevent: injected"
	const first = "event: frame\ndata: " + `{"data":"one\n\nevent: injected"}` + "\n\n"
	for _, terminal := range []string{"done", "error"} {
		t.Run(terminal, func(t *testing.T) {
			t.Parallel()
			w := streamRecorder{httptest.NewRecorder()}
			sw := streamWriter{w: w, maxTotal: int64(len(first))}
			if err := sw.emit([]byte(frame)); err != nil {
				t.Fatal(err)
			}
			if !w.Flushed || w.Body.String() != first || w.Header().Get("X-Accel-Buffering") != "no" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
				t.Fatalf("SSE %v %q", w.Header(), w.Body)
			}
			if err := sw.emit([]byte("overflow")); !errors.Is(err, invoke.ErrResponseTooLarge) {
				t.Fatalf("overflow %v", err)
			}
			out := &kernel.Outcome{}
			if terminal == "error" {
				out.Err = fault.ServerError(502, "broken", "failed")
			}
			sw.finish(kernel.MemberTrail{ID: "request", Route: "local"}, out)
			payload, ok := strings.CutPrefix(w.Body.String(), first+"event: "+terminal+"\ndata: ")
			var data struct {
				ID, Model, Code, Message string
				Status                   int
			}
			if !ok || !strings.HasSuffix(payload, "\n\n") || json.Unmarshal([]byte(payload), &data) != nil {
				t.Fatalf("terminal framing %q", w.Body)
			}
			if terminal == "done" && (data.ID != "request" || data.Model != "local") || terminal == "error" && (data.Code != "broken" || data.Status != 502 || data.Message != "failed") {
				t.Fatalf("terminal %s", payload)
			}
		})
	}
}

func TestNativeOperationPreservesResponsePrecision(t *testing.T) {
	t.Parallel()
	const body = `{"data":[{"score":0.123456789012345678901,"id":9007199254740993}]}`
	result := response(kernel.MemberTrail{Route: "search"}, &wire.Completion{Body: []byte(body)}, request{Operation: "rerank"})
	raw, err := json.Marshal(result["response"])
	if err != nil || string(raw) != body || result["response_raw"] != body {
		t.Fatalf("native response %s raw %v err %v", raw, result["response_raw"], err)
	}
}

func TestChatControlsPreserveExplicitZeroAndFalse(t *testing.T) {
	t.Parallel()
	schema := json.RawMessage(`{"type":"object"}`)
	in := request{Model: "route", Input: "question", Stream: new(true), Temperature: new(0.0), MaxOutputTokens: new(int64(20)),
		Tools:          []tool{{Name: "search", Description: new("lookup"), InputSchema: schema}},
		ResponseFormat: &format{Type: "json_schema", Name: "answer", Schema: schema, Strict: new(false)}}
	body, err := in.chatBody()
	if err != nil {
		t.Fatal(err)
	}
	var chat struct {
		Temperature *float64
		Stream      bool
		Tokens      int `json:"max_completion_tokens"`
		Tools       []struct {
			Type     string
			Function struct {
				Name, Description string
				Parameters        json.RawMessage
			}
		}
		Format struct {
			Type   string
			Schema format `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(body, &chat); err != nil {
		t.Fatal(err)
	}
	if !chat.Stream || chat.Temperature == nil || *chat.Temperature != 0 || chat.Tokens != 20 || len(chat.Tools) != 1 || chat.Tools[0].Type != "function" {
		t.Fatalf("controls %s", body)
	}
	fn := chat.Tools[0].Function
	if fn.Name != "search" || fn.Description != "lookup" || string(fn.Parameters) != string(schema) {
		t.Fatalf("tool %s", body)
	}
	f := chat.Format.Schema
	if chat.Format.Type != "json_schema" || f.Name != "answer" || f.Strict == nil || *f.Strict || string(f.Schema) != string(schema) {
		t.Fatalf("format %s", body)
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
