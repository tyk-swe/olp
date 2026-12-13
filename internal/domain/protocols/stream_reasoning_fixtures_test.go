package protocols_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/tests/fixtures"
)

func reasoningFixture(t *testing.T, path string) []byte {
	t.Helper()
	body, err := fixtures.Files.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func bedrockReasoningFixture(t *testing.T) []byte {
	t.Helper()
	var events []struct {
		Name    string          `json:"event"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(reasoningFixture(t, "streams/bedrock-converse-reasoning.json"), &events); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, event := range events {
		out.Write(bedrockMessage("event", event.Name, string(event.Payload)))
	}
	return out.Bytes()
}

func chatReasoningChannels(t *testing.T, frames []byte) []string {
	t.Helper()
	var channels []string
	for line := range bytes.Lines(frames) {
		if !bytes.HasPrefix(line, []byte("data: {")) {
			continue
		}
		var event struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					Reasoning string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))), &event); err != nil {
			t.Fatal(err)
		}
		if len(event.Choices) == 0 {
			continue
		}
		if event.Choices[0].Delta.Reasoning != "" {
			channels = append(channels, "reasoning:"+event.Choices[0].Delta.Reasoning)
		}
		if event.Choices[0].Delta.Content != "" {
			channels = append(channels, "content:"+event.Choices[0].Delta.Content)
		}
	}
	return channels
}

func objectValue(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func arrayValue(value any) []any {
	array, _ := value.([]any)
	return array
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func answerChannelText(t *testing.T, target wire.Format, frames []byte) []string {
	t.Helper()
	var answers []string
	for line := range bytes.Lines(frames) {
		if !bytes.HasPrefix(line, []byte("data: {")) {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))), &event); err != nil {
			t.Fatal(err)
		}
		switch target {
		case wire.Anthropic:
			if event["type"] == "content_block_delta" {
				if delta, ok := event["delta"].(map[string]any); ok && delta["type"] == "text_delta" {
					answers = append(answers, stringValue(delta["text"]))
				}
			}
		case wire.Responses:
			if event["type"] == "response.output_text.delta" {
				answers = append(answers, stringValue(event["delta"]))
			}
		case wire.Gemini:
			for _, candidate := range arrayValue(event["candidates"]) {
				content := objectValue(objectValue(candidate)["content"])
				for _, part := range arrayValue(content["parts"]) {
					part := objectValue(part)
					if part["thought"] != true && part["text"] != "" {
						answers = append(answers, stringValue(part["text"]))
					}
				}
			}
		}
	}
	return answers
}

func TestReasoningStreamFixturesProjectOrderedPublicTextToChat(t *testing.T) {
	t.Parallel()
	sources := map[wire.Format][]byte{
		wire.Chat:      reasoningFixture(t, "streams/openai-chat-reasoning.sse"),
		wire.Responses: reasoningFixture(t, "streams/openai-responses-reasoning.sse"),
		wire.Anthropic: reasoningFixture(t, "streams/anthropic-messages-reasoning.sse"),
		wire.Gemini:    reasoningFixture(t, "streams/gemini-generate-content-reasoning.sse"),
		wire.Bedrock:   bedrockReasoningFixture(t),
	}
	want := []string{"reasoning:pl", "reasoning:an", "content:answer"}
	for source, body := range sources {
		t.Run(string(source), func(t *testing.T) {
			var frames bytes.Buffer
			if _, err := protocols.Stream(source, wire.Chat, bytes.NewReader(body), 8192, "route", func(frame []byte) error {
				_, err := frames.Write(frame)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			got := chatReasoningChannels(t, frames.Bytes())
			if len(got) != len(want) {
				t.Fatalf("channels=%v frames=%s", got, frames.Bytes())
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("channels=%v want %v", got, want)
				}
			}
			if bytes.Contains(frames.Bytes(), []byte("opaque-signature")) {
				t.Fatalf("opaque reasoning state leaked: %s", frames.Bytes())
			}
		})
	}
}

func TestChatReasoningFixtureReachesOptedInGeminiStream(t *testing.T) {
	t.Parallel()
	native, err := protocols.Parse(wire.Chat, []byte(`{"model":"route","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	caller, err := protocols.Parse(wire.GeminiStream, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":1,"thinkingConfig":{"includeThoughts":true}}}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	var frames bytes.Buffer
	_, err = protocols.PrepareResponse(native, caller, "route", "").Stream(bytes.NewReader(reasoningFixture(t, "streams/openai-chat-reasoning.sse")), 8192, func(frame []byte) error {
		_, err := frames.Write(frame)
		return err
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var thoughts, answers []string
	for line := range bytes.Lines(frames.Bytes()) {
		if !bytes.HasPrefix(line, []byte("data: {")) {
			continue
		}
		var event struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))), &event); err != nil {
			t.Fatal(err)
		}
		if len(event.Candidates) == 0 {
			continue
		}
		for _, part := range event.Candidates[0].Content.Parts {
			if part.Thought {
				thoughts = append(thoughts, part.Text)
			} else if part.Text != "" {
				answers = append(answers, part.Text)
			}
		}
	}
	if len(thoughts) != 2 || thoughts[0] != "pl" || thoughts[1] != "an" || len(answers) != 1 || answers[0] != "answer" {
		t.Fatalf("thoughts=%v answers=%v frames=%s", thoughts, answers, frames.Bytes())
	}
	capture := protocols.NewCaptureStream(wire.GeminiStream, 8192, true, true)
	if err := capture.Push(frames.Bytes()); err != nil {
		t.Fatal(err)
	}
	captured, _, err := capture.Finish()
	if err != nil || captured != "answer" {
		t.Fatalf("capture=%q err=%v", captured, err)
	}
}

func TestReasoningStreamFixturesSeparatePublicReasoningFromAnswers(t *testing.T) {
	t.Parallel()
	sources := map[wire.Format][]byte{
		wire.Anthropic: reasoningFixture(t, "streams/gemini-generate-content-reasoning.sse"),
		wire.Responses: reasoningFixture(t, "streams/anthropic-messages-reasoning.sse"),
		wire.Gemini:    reasoningFixture(t, "streams/anthropic-messages-reasoning.sse"),
	}
	sourceFormats := map[wire.Format]wire.Format{wire.Anthropic: wire.Gemini, wire.Responses: wire.Anthropic, wire.Gemini: wire.Anthropic}
	for _, target := range []wire.Format{wire.Anthropic, wire.Responses, wire.Gemini} {
		t.Run(string(target), func(t *testing.T) {
			var frames bytes.Buffer
			if _, err := protocols.Stream(sourceFormats[target], target, bytes.NewReader(sources[target]), 8192, "route", func(frame []byte) error {
				_, err := frames.Write(frame)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(frames.Bytes(), []byte("opaque-signature")) || !bytes.Contains(frames.Bytes(), []byte(`"pl"`)) || !bytes.Contains(frames.Bytes(), []byte(`"an"`)) {
				t.Fatalf("public reasoning missing or signature leaked to %s: %s", target, frames.Bytes())
			}
			answers := answerChannelText(t, target, frames.Bytes())
			if len(answers) != 1 || answers[0] != "answer" {
				t.Fatalf("answer channel for %s=%v frames=%s", target, answers, frames.Bytes())
			}
		})
	}
}
