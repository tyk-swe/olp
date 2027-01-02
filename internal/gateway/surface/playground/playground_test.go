package playground

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/management"
)

func TestPlaygroundValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields string
		stream       bool
		field        string
	}{
		{"limits", `"input":"ok","temperature":2,"top_p":0.9,"max_output_tokens":1048576`, false, ""},
		{"multi-turn with system", `"system":"Be brief","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"more"}],"top_p":1`, false, ""},
		{"temperature", `"input":"ok","temperature":-0.1`, false, "temperature"},
		{"top_p floor", `"input":"ok","top_p":-0.1`, false, "top_p"},
		{"top_p ceiling", `"input":"ok","top_p":1.1`, false, "top_p"},
		{"token floor", `"input":"ok","max_output_tokens":0`, false, "max_output_tokens"},
		{"token ceiling", `"input":"ok","max_output_tokens":1048577`, false, "max_output_tokens"},
		{"raw with options", `"request":{},"temperature":0`, false, "request"},
		{"raw with messages", `"request":{},"messages":[{"role":"user","content":"hi"}]`, false, "request"},
		{"raw with system", `"request":{},"system":"Be brief"`, false, "request"},
		{"raw with top_p", `"request":{},"top_p":0.5`, false, "request"},
		{"input and messages", `"input":"hi","messages":[{"role":"user","content":"hi"}]`, false, "messages"},
		{"invalid message role", `"messages":[{"role":"developer","content":"hi"}]`, false, "messages"},
		{"tool message without tool_call_id", `"messages":[{"role":"tool","content":"hi"}]`, false, "messages"},
		{"tool_call_id on non-tool message", `"messages":[{"role":"user","content":"hi","tool_call_id":"call_1"}]`, false, "messages"},
		{"tool_calls on non-assistant message", `"messages":[{"role":"user","content":"hi","tool_calls":[{"id":"call_1","name":"get_weather","arguments":"{}"}]}]`, false, "messages"},
		{"tool_call missing name", `"messages":[{"role":"assistant","content":"","tool_calls":[{"id":"call_1","name":"","arguments":"{}"}]}]`, false, "messages"},
		{"assistant tool_calls with empty content", `"messages":[{"role":"user","content":"Weather?"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"}]},{"role":"tool","tool_call_id":"call_1","content":"22C"}]`, false, ""},
		{"tool_choice without tools", `"input":"hi","tool_choice":"auto"`, false, "tool_choice"},
		{"tool_choice with raw request", `"request":{},"tool_choice":"auto"`, false, "request"},
		{"tool_choice invalid string", `"input":"hi","tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":"always"`, false, "tool_choice"},
		{"tool_choice invalid object", `"input":"hi","tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":{"type":"function","function":{"name":""}}`, false, "tool_choice"},
		{"tool_choice auto", `"input":"hi","tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":"auto"`, false, ""},
		{"tool_choice none", `"input":"hi","tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":"none"`, false, ""},
		{"tool_choice required", `"input":"hi","tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":"required"`, false, ""},
		{"tool_choice named function", `"input":"hi","tools":[{"name":"get_weather","input_schema":{"type":"object"}}],"tool_choice":{"type":"function","function":{"name":"get_weather"}}`, false, ""},
		{"empty message content", `"messages":[{"role":"user","content":""}]`, false, "messages"},
		{"missing input and messages", `"temperature":0.5`, false, "input"},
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

func TestPlaygroundContractBoundsMaxOutputTokens(t *testing.T) {
	t.Parallel()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatal(err)
	}
	var bounds struct{ Minimum, Maximum *int64 }
	if err := json.Unmarshal(doc.Components.Schemas["PlaygroundRequest"].Properties["max_output_tokens"], &bounds); err != nil {
		t.Fatal(err)
	}
	if bounds.Minimum == nil || bounds.Maximum == nil {
		t.Fatal("the contract leaves max_output_tokens unbounded")
	}
	for tokens, admitted := range map[int64]bool{
		*bounds.Minimum - 1: false, *bounds.Minimum: true, *bounds.Maximum: true, *bounds.Maximum + 1: false,
	} {
		in := request{Model: "route", Input: "hi", MaxOutputTokens: &tokens}
		if err := in.validate(false); (err == nil) != admitted {
			t.Errorf("max_output_tokens=%d: %v, want admitted=%t as the contract declares", tokens, err, admitted)
		}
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

func TestPlaygroundMultiTurnSurfaceEncoding(t *testing.T) {
	t.Parallel()
	sys := "You are concise."
	topP := 0.85
	for _, surface := range []string{"openai", "anthropic", "gemini"} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			surf := surface
			in := request{
				Model:   "support-chat",
				Surface: &surf,
				System:  &sys,
				TopP:    &topP,
				Messages: []message{
					{Role: "user", Content: "First question"},
					{Role: "assistant", Content: "First answer"},
					{Role: "user", Content: "Follow-up"},
				},
			}
			parsed, err := in.parse("generation", "unary", nil)
			if err != nil {
				t.Fatalf("parse(%s): %v", surface, err)
			}
			raw, err := json.Marshal(parsed.Request.Document())
			if err != nil {
				t.Fatal(err)
			}
			doc := string(raw)
			if !strings.Contains(doc, "You are concise.") || !strings.Contains(doc, "First question") || !strings.Contains(doc, "First answer") || !strings.Contains(doc, "Follow-up") {
				t.Fatalf("%s encoded document missing system or turns: %s", surface, doc)
			}
			if !strings.Contains(doc, "0.85") {
				t.Fatalf("%s encoded document missing top_p: %s", surface, doc)
			}
		})
	}
}

func TestPlaygroundResponseAndStreamMetadata(t *testing.T) {
	t.Parallel()
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price: rates.Price{
			ProviderKind: "openai",
			Model:        "gpt-4.1-mini",
			Operation:    "generation",
			Currency:     "USD",
			TokenRates: rates.TokenRates{
				InputPerMillion:  new("1"),
				OutputPerMillion: new("4"),
			},
		},
	})
	discount, err := rates.NewRoutingDiscount(rates.RoutingDiscount{Multiplier: "0.5"})
	if err != nil {
		t.Fatal(err)
	}
	firstOut := 180 * time.Millisecond
	firstChunk := 95 * time.Millisecond
	usage := &wire.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}
	completion := &wire.Completion{
		OutputText:    "Check Retry-After first.",
		ProviderModel: "gpt-4.1-mini",
		FinishReason:  "stop",
		Usage:         usage,
	}

	t.Run("priced unary and stream with FirstOutput and discount", func(t *testing.T) {
		t.Parallel()
		trail := kernel.MemberTrail{
			ID:      "req-1",
			Route:   "support-chat",
			Elapsed: 1120 * time.Millisecond,
			Facts: []events.AttemptFact{{
				Class:       kernel.ClassSuccess,
				Status:      200,
				FirstOutput: &firstOut,
				FirstChunk:  &firstChunk,
				Price:       price,
				Discount:    discount,
				StartedAt:   time.Unix(1000, 0).UTC(),
			}},
		}
		// Base cost: (1000 * 1 + 500 * 4) / 1e6 = 0.003; with 0.5 discount = 0.0015
		body := response(trail, completion, request{Model: "support-chat", Input: "hi"}, nil)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			LatencyMS     int64   `json:"latency_ms"`
			TTFTMS        *int64  `json:"ttft_ms"`
			ProviderModel *string `json:"provider_model"`
			FinishReason  *string `json:"finish_reason"`
			EstimatedCost *string `json:"estimated_cost"`
			Currency      *string `json:"currency"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.LatencyMS != 1120 || got.TTFTMS == nil || *got.TTFTMS != 180 {
			t.Fatalf("unexpected unary timing: %s", raw)
		}
		if got.ProviderModel == nil || *got.ProviderModel != "gpt-4.1-mini" || got.FinishReason == nil || *got.FinishReason != "stop" {
			t.Fatalf("unexpected unary model/finish: %s", raw)
		}
		if got.EstimatedCost == nil || *got.EstimatedCost != "0.0015" || got.Currency == nil || *got.Currency != "USD" {
			t.Fatalf("unexpected unary cost: %s", raw)
		}

		rec := httptest.NewRecorder()
		sw := &streamWriter{w: rec, maxTotal: 1 << 20}
		sw.finish(trail, &kernel.Outcome{Completion: completion}, nil)
		sse := rec.Body.String()
		if !strings.Contains(sse, "event: done\n") {
			t.Fatalf("missing done event: %s", sse)
		}
		dataLine := strings.TrimPrefix(strings.Split(strings.TrimSpace(sse), "\n")[1], "data: ")
		var streamGot struct {
			LatencyMS     int64   `json:"latency_ms"`
			TTFTMS        *int64  `json:"ttft_ms"`
			ProviderModel *string `json:"provider_model"`
			FinishReason  *string `json:"finish_reason"`
			EstimatedCost *string `json:"estimated_cost"`
			Currency      *string `json:"currency"`
		}
		if err := json.Unmarshal([]byte(dataLine), &streamGot); err != nil {
			t.Fatal(err)
		}
		if streamGot.LatencyMS != 1120 || streamGot.TTFTMS == nil || *streamGot.TTFTMS != 180 {
			t.Fatalf("unexpected stream timing: %s", dataLine)
		}
		if streamGot.ProviderModel == nil || *streamGot.ProviderModel != "gpt-4.1-mini" || streamGot.FinishReason == nil || *streamGot.FinishReason != "stop" {
			t.Fatalf("unexpected stream model/finish: %s", dataLine)
		}
		if streamGot.EstimatedCost == nil || *streamGot.EstimatedCost != "0.0015" || streamGot.Currency == nil || *streamGot.Currency != "USD" {
			t.Fatalf("unexpected stream cost: %s", dataLine)
		}
	})

	t.Run("unpriced falls back to FirstChunk and emits null estimated_cost", func(t *testing.T) {
		t.Parallel()
		trail := kernel.MemberTrail{
			ID:      "req-2",
			Route:   "unpriced-route",
			Elapsed: 420 * time.Millisecond,
			Facts: []events.AttemptFact{{
				Class:      kernel.ClassSuccess,
				Status:     200,
				FirstChunk: &firstChunk,
			}},
		}
		body := response(trail, completion, request{Model: "unpriced-route", Input: "hi"}, nil)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"estimated_cost":null`) || !strings.Contains(string(raw), `"ttft_ms":95`) {
			t.Fatalf("expected null estimated_cost and FirstChunk ttft_ms=95, got %s", raw)
		}
	})
}

func TestPlaygroundImageAttachmentValidation(t *testing.T) {
	t.Parallel()
	const samplePNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	for _, tc := range []struct {
		name, fields string
		field        string
	}{
		{"inline image with empty input", `"input":"","attachments":[{"url":"` + samplePNG + `","mime_type":"image/png","filename":"pixel.png"}]`, ""},
		{"https image url with text", `"input":"describe","attachments":[{"url":"https://example.com/cat.jpg"}]`, ""},
		{"message with image and empty content", `"messages":[{"role":"user","content":"","attachments":[{"url":"` + samplePNG + `"}]}]`, ""},
		{"five images allowed", `"input":"compare","attachments":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"},{"url":"https://example.com/4.png"},{"url":"https://example.com/5.png"}]`, ""},
		{"six images rejected", `"input":"compare","attachments":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"},{"url":"https://example.com/4.png"},{"url":"https://example.com/5.png"},{"url":"https://example.com/6.png"}]`, "attachments"},
		{"unsupported inline mime", `"input":"hi","attachments":[{"url":"data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="}]`, "attachments"},
		{"non-https url rejected", `"input":"hi","attachments":[{"url":"http://example.com/cat.png"}]`, "attachments"},
		{"invalid base64 rejected", `"input":"hi","attachments":[{"url":"data:image/png;base64,%%%invalid%%%"}]`, "attachments"},
		{"mismatched mime_type rejected", `"input":"hi","attachments":[{"url":"` + samplePNG + `","mime_type":"image/jpeg"}]`, "attachments"},
		{"invalid detail rejected", `"input":"hi","attachments":[{"url":"` + samplePNG + `","detail":"ultra"}]`, "attachments"},
		{"assistant message attachments rejected", `"messages":[{"role":"assistant","content":"hi","attachments":[{"url":"` + samplePNG + `"}]}]`, "messages"},
		{"raw request with attachments rejected", `"request":{},"attachments":[{"url":"` + samplePNG + `"}]`, "request"},
		{"messages with top-level attachments rejected", `"attachments":[{"url":"` + samplePNG + `"}],"messages":[{"role":"user","content":"hi"}]`, "messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var in request
			if err := json.Unmarshal([]byte(`{"model":"vision-route",`+tc.fields+`}`), &in); err != nil {
				t.Fatal(err)
			}
			err := in.validate(false)
			if tc.field == "" && err == nil {
				return
			}
			if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != tc.field || tc.field == "" {
				t.Fatalf("validation %v want field %q", err, tc.field)
			}
		})
	}

	t.Run("oversized payload rejected", func(t *testing.T) {
		t.Parallel()
		oversized := "data:image/png;base64," + strings.Repeat("A", BodyLimit)
		in := request{
			Model:       "vision-route",
			Attachments: []attachment{{URL: oversized}},
		}
		err := in.validate(false)
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != "attachments" {
			t.Fatalf("expected 422 on attachments for oversized payload, got %v", err)
		}
	})

	t.Run("body limit is 10 MiB", func(t *testing.T) {
		t.Parallel()
		if BodyLimit != 10<<20 {
			t.Fatalf("BodyLimit = %d, want %d", BodyLimit, 10<<20)
		}
	})
}

func TestPlaygroundMultimodalSurfaceEncoding(t *testing.T) {
	t.Parallel()
	const samplePNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

	for _, tc := range []struct {
		surface      string
		wantContains []string
	}{
		{"openai", []string{`"type":"image_url"`, `"data:image/png;base64,`, `"What is in this image?"`}},
		{"anthropic", []string{`"type":"image"`, `"media_type":"image/png"`, `"type":"base64"`, `"What is in this image?"`}},
		{"gemini", []string{`"inlineData"`, `"mimeType":"image/png"`, `"What is in this image?"`}},
	} {
		t.Run("inline/"+tc.surface, func(t *testing.T) {
			t.Parallel()
			surf := tc.surface
			in := request{
				Model:   "vision-route",
				Surface: &surf,
				Input:   "What is in this image?",
				Attachments: []attachment{
					{URL: samplePNG, MIMEType: "image/png", Filename: "pixel.png"},
				},
			}
			if err := in.validate(false); err != nil {
				t.Fatalf("validate: %v", err)
			}
			parsed, err := in.parse("generation", "unary", nil)
			if err != nil {
				t.Fatalf("parse(%s): %v", tc.surface, err)
			}
			raw, err := json.Marshal(parsed.Request.Document())
			if err != nil {
				t.Fatal(err)
			}
			doc := string(raw)
			for _, want := range tc.wantContains {
				if !strings.Contains(doc, want) {
					t.Fatalf("%s encoded doc missing %q: %s", tc.surface, want, doc)
				}
			}
		})
	}

	for _, tc := range []struct {
		surface      string
		wantContains []string
	}{
		{"openai", []string{`"type":"image_url"`, `"https://example.com/photo.png"`}},
		{"anthropic", []string{`"type":"image"`, `"type":"url"`, `"https://example.com/photo.png"`}},
	} {
		t.Run("url/"+tc.surface, func(t *testing.T) {
			t.Parallel()
			surf := tc.surface
			in := request{
				Model:   "vision-route",
				Surface: &surf,
				Messages: []message{
					{
						Role:        "user",
						Content:     "",
						Attachments: []attachment{{URL: "https://example.com/photo.png"}},
					},
				},
			}
			if err := in.validate(false); err != nil {
				t.Fatalf("validate: %v", err)
			}
			parsed, err := in.parse("generation", "unary", nil)
			if err != nil {
				t.Fatalf("parse(%s): %v", tc.surface, err)
			}
			raw, err := json.Marshal(parsed.Request.Document())
			if err != nil {
				t.Fatal(err)
			}
			doc := string(raw)
			for _, want := range tc.wantContains {
				if !strings.Contains(doc, want) {
					t.Fatalf("%s encoded doc missing %q: %s", tc.surface, want, doc)
				}
			}
		})
	}
}

func TestPlaygroundToolLoopMultiSurfaceEncoding(t *testing.T) {
	t.Parallel()
	desc := "Get weather for a city"
	base := func(surface string) request {
		surf := surface
		return request{
			Model:   "tool-route",
			Surface: &surf,
			Tools: []tool{
				{
					Name:        "get_weather",
					Description: &desc,
					InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
				},
			},
			ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"get_weather"}}`),
			Messages: []message{
				{Role: "user", Content: "What is the weather in Paris?"},
				{
					Role:    "assistant",
					Content: "",
					ToolCalls: []toolCall{
						{ID: "call_weather_1", Name: "get_weather", Arguments: `{"city":"Paris"}`},
					},
				},
				{Role: "tool", ToolCallID: "call_weather_1", Content: `{"temp_c":22,"condition":"sunny"}`},
			},
		}
	}

	for _, tc := range []struct {
		surface      string
		wantContains []string
	}{
		{
			surface:      "openai",
			wantContains: []string{`"tool_calls"`, `"call_weather_1"`, `"get_weather"`, `"role":"tool"`, `"tool_call_id":"call_weather_1"`, `"tool_choice":{"type":"function","function":{"name":"get_weather"}}`},
		},
		{
			surface:      "anthropic",
			wantContains: []string{`"tool_use"`, `"call_weather_1"`, `"get_weather"`, `"tool_result"`, `"tool_use_id":"call_weather_1"`, `"tool_choice":{"name":"get_weather","type":"tool"}`},
		},
		{
			surface:      "gemini",
			wantContains: []string{`"functionCall"`, `"get_weather"`, `"functionResponse"`, `"allowedFunctionNames":["get_weather"]`},
		},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			t.Parallel()
			in := base(tc.surface)
			if err := in.validate(false); err != nil {
				t.Fatalf("validate(%s): %v", tc.surface, err)
			}
			parsed, err := in.parse("generation", "unary", nil)
			if err != nil {
				t.Fatalf("parse(%s): %v", tc.surface, err)
			}
			raw, err := json.Marshal(parsed.Request.Document())
			if err != nil {
				t.Fatal(err)
			}
			doc := string(raw)
			for _, want := range tc.wantContains {
				if !strings.Contains(doc, want) {
					t.Fatalf("%s encoded doc missing %q: %s", tc.surface, want, doc)
				}
			}
		})
	}

	t.Run("bedrock", func(t *testing.T) {
		t.Parallel()
		in := base("openai")
		if err := in.validate(false); err != nil {
			t.Fatalf("validate: %v", err)
		}
		parsed, err := in.parse("generation", "unary", nil)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		encoded, _, err := protocols.Encode(parsed.Request, "bedrock", "bedrock", "anthropic.claude-3-5-sonnet", nil)
		if err != nil {
			t.Fatalf("encode bedrock: %v", err)
		}
		doc := string(encoded)
		for _, want := range []string{`"toolUse"`, `"call_weather_1"`, `"get_weather"`, `"toolResult"`, `"toolChoice":{"tool":{"name":"get_weather"}}`} {
			if !strings.Contains(doc, want) {
				t.Fatalf("bedrock encoded doc missing %q: %s", want, doc)
			}
		}
	})
}
