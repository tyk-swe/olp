package protocols

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/tests/fixtures"
)

func outObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func outArray(value any) []any {
	array, _ := value.([]any)
	return array
}

func outString(value any) string {
	text, _ := value.(string)
	return text
}

func outNumber(value any) float64 {
	number, _ := value.(float64)
	return number
}

func reasoningRequest(t *testing.T, family wire.Format, body string) *wire.Request {
	t.Helper()
	request, err := Parse(family, []byte(body), "route")
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func decodedJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUnaryReasoningTextProjectsOnlyPublicText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		family wire.Format
		body   string
	}{
		{"anthropic", wire.Anthropic, `{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"thinking","thinking":"plan","signature":"opaque"},{"type":"redacted_thinking","data":"opaque-redacted"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`},
		{"gemini", wire.Gemini, `{"candidates":[{"content":{"role":"model","parts":[{"text":"plan","thought":true,"thoughtSignature":"opaque"},{"text":"answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`},
		{"bedrock", wire.Bedrock, `{"output":{"message":{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"plan","signature":"opaque"}}},{"reasoningContent":{"redactedContent":"opaque"}},{"text":"answer"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":2,"totalTokens":3}}`},
		{"chat", wire.Chat, `{"id":"chatcmpl_1","object":"chat.completion","created":0,"model":"route","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"answer","reasoning_content":"plan"}}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`},
		{"responses", wire.Responses, `{"id":"resp_1","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"pla"},{"type":"summary_text","text":"n"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			completion, err := Decode(test.family, wire.Chat, []byte(test.body), "route", "")
			if err != nil {
				t.Fatal(err)
			}
			if completion.OutputText != "answer" || completion.ReasoningText != "plan" {
				t.Fatalf("text=%q reasoning=%q", completion.OutputText, completion.ReasoningText)
			}
			body := decodedJSON(t, completion.Body)
			message := outObject(outObject(outArray(body["choices"])[0])["message"])
			if message["reasoning_content"] != "plan" || message["content"] != "answer" {
				t.Fatalf("message=%v", message)
			}
			if bytes.Contains(completion.Body, []byte("opaque")) {
				t.Fatalf("opaque reasoning state leaked: %s", completion.Body)
			}
			captured, _, err := CaptureResponse(wire.Chat, completion.Body, true, true)
			if err != nil || captured != "answer" {
				t.Fatalf("capture=%q err=%v", captured, err)
			}
		})
	}
}

func TestTranslatedGeminiReasoningVisibilityFollowsIncludeThoughts(t *testing.T) {
	t.Parallel()
	native := reasoningRequest(t, wire.Anthropic, `{"model":"route","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"thinking","thinking":"plan","signature":"opaque"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`)
	tests := []struct {
		name    string
		config  string
		visible bool
	}{
		{"missing", ``, false},
		{"false", `,"thinkingConfig":{"includeThoughts":false}`, false},
		{"true", `,"thinkingConfig":{"includeThoughts":true}`, true},
		{"explicit off", `,"thinkingConfig":{"includeThoughts":true,"thinkingBudget":0}`, false},
		{"off budget with level", `,"thinkingConfig":{"includeThoughts":true,"thinkingBudget":0,"thinkingLevel":"low"}`, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			caller := reasoningRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":1`+test.config+`}}`)
			completion, err := PrepareResponse(native, caller, "route", "").Project(body)
			if err != nil {
				t.Fatal(err)
			}
			candidate := outObject(outArray(decodedJSON(t, completion.Body)["candidates"])[0])
			parts := outArray(outObject(candidate["content"])["parts"])
			if test.visible {
				if len(parts) != 2 || outObject(parts[0])["thought"] != true || outObject(parts[0])["text"] != "plan" || outObject(parts[1])["text"] != "answer" {
					t.Fatalf("parts=%v", parts)
				}
			} else if len(parts) != 1 || outObject(parts[0])["text"] != "answer" || bytes.Contains(completion.Body, []byte("plan")) {
				t.Fatalf("hidden reasoning rendered: %s", completion.Body)
			}
			if bytes.Contains(completion.Body, []byte("opaque")) || bytes.Contains(completion.Body, []byte("thoughtSignature")) {
				t.Fatalf("opaque reasoning state leaked: %s", completion.Body)
			}
			captured, _, err := CaptureResponse(wire.Gemini, completion.Body, true, true)
			if err != nil || captured != "answer" {
				t.Fatalf("capture=%q err=%v", captured, err)
			}
		})
	}
}

func TestUnaryReasoningStaysWithinItsCandidate(t *testing.T) {
	t.Parallel()
	body := []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"one plan","thought":true},{"text":"one"}]},"finishReason":"STOP"},{"index":1,"content":{"role":"model","parts":[{"text":"two plan","thought":true},{"text":"two"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`)
	completion, err := Decode(wire.Gemini, wire.Chat, body, "route", "")
	if err != nil {
		t.Fatal(err)
	}
	choices := outArray(decodedJSON(t, completion.Body)["choices"])
	for i, want := range [][2]string{{"one plan", "one"}, {"two plan", "two"}} {
		message := outObject(outObject(choices[i])["message"])
		if message["reasoning_content"] != want[0] || message["content"] != want[1] {
			t.Fatalf("choice %d message=%v", i, message)
		}
	}
}

func TestUnaryGeminiReasoningStaysWithinItsCandidateThroughProjectDecoded(t *testing.T) {
	t.Parallel()
	native := reasoningRequest(t, wire.Chat, `{"model":"route","n":2,"messages":[{"role":"user","content":"hi"}]}`)
	caller := reasoningRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":2,"thinkingConfig":{"includeThoughts":true}}}`)
	body := []byte(`{"id":"chatcmpl_1","object":"chat.completion","created":0,"model":"route","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"one","reasoning_content":"one plan"}},{"index":1,"finish_reason":"stop","message":{"role":"assistant","content":"two","reasoning_content":"two plan"}}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
	codec := PrepareResponse(native, caller, "route", "")
	projected, err := codec.Project(body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := codec.Native(body)
	if err != nil {
		t.Fatal(err)
	}
	fast, err := codec.ProjectDecoded(body, decoded)
	if err != nil {
		t.Fatal(err)
	}
	for name, completion := range map[string]*wire.Completion{"project": projected, "projectDecoded": fast} {
		candidates := outArray(decodedJSON(t, completion.Body)["candidates"])
		for i, want := range [][2]string{{"one plan", "one"}, {"two plan", "two"}} {
			parts := outArray(outObject(outObject(candidates[i])["content"])["parts"])
			if len(parts) != 2 || outObject(parts[0])["thought"] != true || outObject(parts[0])["text"] != want[0] || outObject(parts[1])["text"] != want[1] {
				t.Fatalf("%s candidate %d parts=%v body=%s", name, i, parts, completion.Body)
			}
		}
	}
}

func streamDataObjects(t *testing.T, frames []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range bytes.Lines(frames) {
		if !bytes.HasPrefix(line, []byte("data: {")) {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))), &event); err != nil {
			t.Fatal(err)
		}
		out = append(out, event)
	}
	return out
}

func TestAnthropicStreamReasoningReachesChatBeforeAnswerWithoutSignature(t *testing.T) {
	t.Parallel()
	source := "data: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n" +
		"data: " + `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"pl"}}` + "\n\n" +
		"data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"an"}}` + "\n\n" +
		"data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque"}}` + "\n\n" +
		"data: " + `{"type":"content_block_stop","index":0}` + "\n\n" +
		"data: " + `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"data: " + `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"answer"}}` + "\n\n" +
		"data: " + `{"type":"content_block_stop","index":1}` + "\n\n" +
		"data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":1,"output_tokens":2}}` + "\n\n" +
		"data: " + `{"type":"message_stop"}` + "\n\n"
	var frames bytes.Buffer
	if _, err := Stream(wire.Anthropic, wire.Chat, strings.NewReader(source), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err }); err != nil {
		t.Fatal(err)
	}
	var channels []string
	for _, event := range streamDataObjects(t, frames.Bytes()) {
		choices := outArray(event["choices"])
		if len(choices) == 0 {
			continue
		}
		delta := outObject(outObject(choices[0])["delta"])
		if text, ok := delta["reasoning_content"]; ok {
			channels = append(channels, "r:"+outString(text))
		}
		if text, ok := delta["content"]; ok {
			channels = append(channels, "c:"+outString(text))
		}
	}
	want := []string{"r:pl", "r:an", "c:answer"}
	if len(channels) != len(want) {
		t.Fatalf("channels=%v frames=%s", channels, frames.Bytes())
	}
	for i := range want {
		if channels[i] != want[i] {
			t.Fatalf("channels=%v want %v", channels, want)
		}
	}
	if bytes.Contains(frames.Bytes(), []byte("opaque")) {
		t.Fatalf("signature leaked: %s", frames.Bytes())
	}
	capture := NewCaptureStream(wire.Chat, 8192, true, true)
	if err := capture.Push(frames.Bytes()); err != nil {
		t.Fatal(err)
	}
	captured, _, err := capture.Finish()
	if err != nil || captured != "answer" {
		t.Fatalf("stream capture=%q err=%v", captured, err)
	}
}

func TestTranslatedGeminiStreamReasoningVisibilityAndNoFinalDuplicate(t *testing.T) {
	t.Parallel()
	native := reasoningRequest(t, wire.Anthropic, `{"model":"route","max_tokens":100,"messages":[{"role":"user","content":"hi"}],"stream":true}`)
	caller := reasoningRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":1,"thinkingConfig":{"includeThoughts":true,"thinkingBudget":0}}}`)
	source, err := fixtures.Files.ReadFile("streams/anthropic-messages-reasoning.sse")
	if err != nil {
		t.Fatal(err)
	}
	var frames bytes.Buffer
	_, err = PrepareResponse(native, caller, "route", "").Stream(bytes.NewReader(source), 8192, func(frame []byte) error { _, err := frames.Write(frame); return err }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(frames.Bytes(), []byte(`"thought":true`)) || bytes.Contains(frames.Bytes(), []byte(`"pl"`)) || bytes.Contains(frames.Bytes(), []byte(`"an"`)) {
		t.Fatalf("explicit-off Gemini reasoning leaked: %s", frames.Bytes())
	}
	if !bytes.Contains(frames.Bytes(), []byte(`"text":"answer"`)) {
		t.Fatalf("answer missing: %s", frames.Bytes())
	}
}

func TestResponsesReasoningSummaryStreamsOnceAndAggregates(t *testing.T) {
	t.Parallel()
	source, err := fixtures.Files.ReadFile("streams/openai-responses-reasoning.sse")
	if err != nil {
		t.Fatal(err)
	}
	aggregate, err := AggregateTranslatedResponses(wire.Chat, bytes.NewReader(source), 8192, "route", nil)
	if err != nil {
		t.Fatal(err)
	}
	if aggregate.ReasoningText != "plan" || aggregate.OutputText != "answer" {
		t.Fatalf("aggregate=%+v", aggregate)
	}
	body := decodedJSON(t, aggregate.Body)
	message := outObject(outObject(outArray(body["choices"])[0])["message"])
	if message["reasoning_content"] != "plan" || message["content"] != "answer" {
		t.Fatalf("aggregate body message=%v", message)
	}
}

func TestResponsesSnapshotOnlyReasoningIsProjected(t *testing.T) {
	t.Parallel()
	body := `{"id":"resp_1","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`
	completion, err := Decode(wire.Responses, wire.Chat, []byte(body), "route", "")
	if err != nil {
		t.Fatal(err)
	}
	if completion.ReasoningText != "plan" || completion.OutputText != "answer" {
		t.Fatalf("completion=%+v", completion)
	}
	if _, err := Decode(wire.Responses, wire.Anthropic, []byte(body), "route", ""); err != nil {
		t.Fatal(err)
	}
	aggregate, err := AggregateTranslatedResponses(wire.Chat, strings.NewReader("data: "+`{"type":"response.completed","response":`+body+`}`+"\n\n"), 8192, "route", nil)
	if err != nil {
		t.Fatal(err)
	}
	if aggregate.ReasoningText != "plan" {
		t.Fatalf("aggregate reasoning=%q", aggregate.ReasoningText)
	}
}

func TestStreamingReasoningStaysWithinItsCandidate(t *testing.T) {
	t.Parallel()
	source := "data: " + `{"responseId":"multi","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"zero plan","thought":true},{"text":"zero"}]}},{"index":1,"content":{"role":"model","parts":[{"text":"one plan","thought":true},{"text":"one"}]}}]}` + "\n\n" +
		"data: " + `{"responseId":"multi","candidates":[{"index":0,"finishReason":"STOP"},{"index":1,"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":4,"totalTokenCount":5}}` + "\n\n"
	var frames bytes.Buffer
	if _, err := Stream(wire.Gemini, wire.Chat, strings.NewReader(source), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err }); err != nil {
		t.Fatal(err)
	}
	seen := map[int][2]string{}
	for _, event := range streamDataObjects(t, frames.Bytes()) {
		choices := outArray(event["choices"])
		if len(choices) == 0 {
			continue
		}
		choice := outObject(choices[0])
		d := outObject(choice["delta"])
		index := int(outNumber(choice["index"]))
		values := seen[index]
		if text, ok := d["reasoning_content"].(string); ok {
			values[0] += text
		}
		if text, ok := d["content"].(string); ok {
			values[1] += text
		}
		seen[index] = values
	}
	if seen[0] != [2]string{"zero plan", "zero"} || seen[1] != [2]string{"one plan", "one"} {
		t.Fatalf("candidate channels=%v frames=%s", seen, frames.Bytes())
	}
}

func TestStreamingGeminiReasoningStaysWithinItsCandidate(t *testing.T) {
	t.Parallel()
	native := reasoningRequest(t, wire.Chat, `{"model":"route","n":2,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	caller := reasoningRequest(t, wire.GeminiStream, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":2,"thinkingConfig":{"includeThoughts":true}}}`)
	source := "data: " + `{"id":"chatcmpl_1","choices":[{"index":0,"delta":{"role":"assistant"}},{"index":1,"delta":{"role":"assistant"}}]}` + "\n\n" +
		"data: " + `{"id":"chatcmpl_1","choices":[{"index":0,"delta":{"reasoning_content":"zero plan"}},{"index":1,"delta":{"reasoning_content":"one plan"}}]}` + "\n\n" +
		"data: " + `{"id":"chatcmpl_1","choices":[{"index":0,"delta":{"content":"zero"},"finish_reason":"stop"},{"index":1,"delta":{"content":"one"},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	var frames bytes.Buffer
	if _, err := PrepareResponse(native, caller, "route", "").Stream(strings.NewReader(source), 8192, func(frame []byte) error { _, err := frames.Write(frame); return err }, nil); err != nil {
		t.Fatal(err)
	}
	seen := map[int][2]string{}
	for _, event := range streamDataObjects(t, frames.Bytes()) {
		candidates := outArray(event["candidates"])
		if len(candidates) == 0 {
			continue
		}
		candidate := outObject(candidates[0])
		index := int(outNumber(candidate["index"]))
		content, ok := candidate["content"].(map[string]any)
		if !ok {
			continue
		}
		values := seen[index]
		for _, value := range outArray(content["parts"]) {
			part := outObject(value)
			if part["thought"] == true {
				values[0] += outString(part["text"])
			} else {
				values[1] += outString(part["text"])
			}
		}
		seen[index] = values
	}
	if seen[0] != [2]string{"zero plan", "zero"} || seen[1] != [2]string{"one plan", "one"} {
		t.Fatalf("candidate channels=%v frames=%s", seen, frames.Bytes())
	}
}

func TestResponsesReasoningSnapshotDisagreementRefusesBeforeRewrite(t *testing.T) {
	t.Parallel()
	source := "data: " + `{"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}` + "\n\n" +
		"data: " + `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"pl"}` + "\n\n" +
		"data: " + `{"type":"response.reasoning_summary_text.done","output_index":0,"summary_index":0,"text":"different"}` + "\n\n" +
		"data: " + `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"
	var frames bytes.Buffer
	_, err := Stream(wire.Responses, wire.Chat, strings.NewReader(source), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err })
	if err == nil || !strings.Contains(err.Error(), "disagrees") {
		t.Fatalf("disagreement error=%v frames=%s", err, frames.Bytes())
	}
	if bytes.Contains(frames.Bytes(), []byte("different")) {
		t.Fatalf("snapshot rewrote emitted reasoning: %s", frames.Bytes())
	}
}

func TestResponsesReasoningSummaryReachesOptedInGemini(t *testing.T) {
	t.Parallel()
	native := reasoningRequest(t, wire.Responses, `{"model":"route","input":"hi","stream":true}`)
	caller := reasoningRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":1,"thinkingConfig":{"includeThoughts":true}}}`)
	body := []byte(`{"id":"resp_1","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`)
	completion, err := PrepareResponse(native, caller, "route", "").Project(body)
	if err != nil {
		t.Fatal(err)
	}
	parts := outArray(outObject(outObject(outArray(decodedJSON(t, completion.Body)["candidates"])[0])["content"])["parts"])
	if len(parts) != 2 || outObject(parts[0])["thought"] != true || outObject(parts[0])["text"] != "plan" {
		t.Fatalf("unary parts=%v body=%s", parts, completion.Body)
	}
}

func TestResponsesReasoningTextProjectsToChatAndOptedInGemini(t *testing.T) {
	t.Parallel()
	body := []byte(`{"id":"resp_content","status":"completed","output":[{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"pla"},{"type":"reasoning_text","text":"n"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`)
	completion, err := Decode(wire.Responses, wire.Chat, body, "route", "")
	if err != nil {
		t.Fatal(err)
	}
	message := outObject(outObject(outArray(decodedJSON(t, completion.Body)["choices"])[0])["message"])
	if message["reasoning_content"] != "plan" || message["content"] != "answer" {
		t.Fatalf("chat message=%v body=%s", message, completion.Body)
	}

	native := reasoningRequest(t, wire.Responses, `{"model":"route","input":"hi"}`)
	caller := reasoningRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`)
	projected, err := PrepareResponse(native, caller, "route", "").Project(body)
	if err != nil {
		t.Fatal(err)
	}
	parts := outArray(outObject(outObject(outArray(decodedJSON(t, projected.Body)["candidates"])[0])["content"])["parts"])
	if len(parts) != 2 || outObject(parts[0])["thought"] != true || outObject(parts[0])["text"] != "plan" || outObject(parts[1])["text"] != "answer" {
		t.Fatalf("gemini parts=%v body=%s", parts, projected.Body)
	}
}

func TestResponsesReasoningTextStreamsToChatAndOptedInGemini(t *testing.T) {
	t.Parallel()
	events := `data: {"type":"response.created","response":{"id":"resp_content","status":"in_progress","output":[]}}` + "\n\n" +
		`data: {"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"pl"}` + "\n\n" +
		`data: {"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"an"}` + "\n\n" +
		`data: {"type":"response.reasoning_text.done","output_index":0,"content_index":0,"text":"plan"}` + "\n\n" +
		`data: {"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"answer"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp_content","status":"completed","output":[{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"plan"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}` + "\n\n"
	var chat bytes.Buffer
	if _, err := Stream(wire.Responses, wire.Chat, strings.NewReader(events), 8192, "route", func(frame []byte) error { _, err := chat.Write(frame); return err }); err != nil {
		t.Fatal(err)
	}
	if strings.Count(chat.String(), `"reasoning_content":"pl"`) != 1 || strings.Count(chat.String(), `"reasoning_content":"an"`) != 1 || !strings.Contains(chat.String(), `"content":"answer"`) {
		t.Fatalf("chat reasoning stream=%s", chat.Bytes())
	}

	native := reasoningRequest(t, wire.Responses, `{"model":"route","input":"hi","stream":true}`)
	caller := reasoningRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`)
	var gemini bytes.Buffer
	if _, err := PrepareResponse(native, caller, "route", "").Stream(strings.NewReader(events), 8192, func(frame []byte) error { _, err := gemini.Write(frame); return err }, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Count(gemini.String(), `"thought":true`) != 2 || !strings.Contains(gemini.String(), `"text":"answer"`) {
		t.Fatalf("gemini reasoning stream=%s", gemini.Bytes())
	}
}

func TestChatReasoningEffortNoneSuppressesTranslatedReasoning(t *testing.T) {
	t.Parallel()
	native := reasoningRequest(t, wire.Anthropic, `{"model":"route","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	caller := reasoningRequest(t, wire.Chat, `{"model":"route","reasoning_effort":"none","messages":[{"role":"user","content":"hi"}]}`)
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`)
	completion, err := PrepareResponse(native, caller, "route", "").Project(body)
	if err != nil {
		t.Fatal(err)
	}
	message := outObject(outObject(outArray(decodedJSON(t, completion.Body)["choices"])[0])["message"])
	if _, visible := message["reasoning_content"]; visible || message["content"] != "answer" {
		t.Fatalf("reasoning visible in unary chat message=%v", message)
	}

	source := "data: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude","usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n" +
		"data: " + `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"plan"}}` + "\n\n" +
		"data: " + `{"type":"content_block_stop","index":0}` + "\n\n" +
		"data: " + `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"answer"}}` + "\n\n" +
		"data: " + `{"type":"content_block_stop","index":1}` + "\n\n" +
		"data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
		"data: " + `{"type":"message_stop"}` + "\n\n"
	var frames bytes.Buffer
	if _, err := PrepareResponse(native, caller, "route", "").Stream(strings.NewReader(source), 8192, func(frame []byte) error { _, err := frames.Write(frame); return err }, nil); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(frames.Bytes(), []byte("reasoning_content")) || !bytes.Contains(frames.Bytes(), []byte(`"content":"answer"`)) {
		t.Fatalf("reasoning visibility in chat stream=%s", frames.Bytes())
	}
}

func TestNativeOptionalReasoningFieldsDoNotBreakPassThrough(t *testing.T) {
	t.Parallel()
	chat := []byte(`{"id":"chatcmpl_native","object":"chat.completion","created":0,"model":"upstream","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"answer","reasoning_content":{"opaque":true}}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	decoded, err := Decode(wire.Chat, wire.Chat, chat, "route", "")
	if err != nil || !bytes.Contains(decoded.Body, []byte(`"reasoning_content":{"opaque":true}`)) {
		t.Fatalf("native chat optional reasoning changed: body=%s err=%v", decoded.Body, err)
	}

	anthropic := []byte(`{"id":"msg_native","type":"message","role":"assistant","model":"claude-upstream","content":[{"type":"thinking","signature":"opaque"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	decoded, err = Decode(wire.Anthropic, wire.Anthropic, anthropic, "route", "")
	if err != nil || !bytes.Contains(decoded.Body, []byte(`"type":"thinking"`)) {
		t.Fatalf("native anthropic optional reasoning changed: body=%s err=%v", decoded.Body, err)
	}
}

func TestNullResponsesEncryptedReasoningContainsNoState(t *testing.T) {
	t.Parallel()
	body := []byte(`{"id":"resp_null","status":"completed","output":[{"type":"reasoning","id":"rs_1","encrypted_content":null,"summary":[{"type":"summary_text","text":"plan"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`)
	decoded, err := Decode(wire.Responses, wire.Chat, body, "route", "")
	if err != nil || decoded.ReasoningText != "plan" {
		t.Fatalf("null encrypted reasoning decoding=%+v err=%v", decoded, err)
	}
}
