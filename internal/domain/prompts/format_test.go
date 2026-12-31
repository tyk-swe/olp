package prompts

import "testing"

func TestParseRenderFormat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want RenderFormat
		ok   bool
	}{
		{"", FormatCanonical, true},
		{"canonical", FormatCanonical, true},
		{"openai", FormatOpenAI, true},
		{"anthropic", FormatAnthropic, true},
		{"gemini", "", false},
		{"unknown", "", false},
	}
	for _, tc := range cases {
		got, ok := ParseRenderFormat(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseRenderFormat(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestShapeRenderedFormats(t *testing.T) {
	t.Parallel()
	temp := 0.5
	topP := 0.9
	maxOut := int64(256)
	params := &Parameters{Temperature: &temp, TopP: &topP, MaxOutputTokens: &maxOut}
	msgs := []Message{
		{Role: "developer", Content: "Follow instructions."},
		{Role: "user", Content: "Hello Ada"},
	}

	canonical, err := ShapeRendered(FormatCanonical, msgs, params)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	if canonical.System != nil || len(canonical.Messages) != 2 || canonical.DefaultParameters == nil || *canonical.DefaultParameters.MaxOutputTokens != 256 {
		t.Fatalf("unexpected canonical output: %+v", canonical)
	}
	if canonical.Temperature != nil || canonical.TopP != nil || canonical.MaxTokens != nil {
		t.Fatalf("canonical should not set top-level wire params: %+v", canonical)
	}

	openai, err := ShapeRendered(FormatOpenAI, msgs, params)
	if err != nil {
		t.Fatalf("openai: %v", err)
	}
	if openai.System != nil || len(openai.Messages) != 2 || openai.DefaultParameters != nil {
		t.Fatalf("unexpected openai output: %+v", openai)
	}
	if openai.Temperature == nil || *openai.Temperature != 0.5 || openai.TopP == nil || *openai.TopP != 0.9 || openai.MaxTokens == nil || *openai.MaxTokens != 256 {
		t.Fatalf("unexpected openai parameters: %+v", openai)
	}

	anthropic, err := ShapeRendered(FormatAnthropic, msgs, params)
	if err != nil {
		t.Fatalf("anthropic: %v", err)
	}
	if anthropic.System == nil || *anthropic.System != "Follow instructions." {
		t.Fatalf("expected lifted system message, got %+v", anthropic.System)
	}
	if len(anthropic.Messages) != 1 || anthropic.Messages[0].Role != "user" {
		t.Fatalf("unexpected anthropic messages: %+v", anthropic.Messages)
	}
	if anthropic.MaxTokens == nil || *anthropic.MaxTokens != 256 || anthropic.Temperature == nil || *anthropic.Temperature != 0.5 || anthropic.TopP == nil || *anthropic.TopP != 0.9 {
		t.Fatalf("unexpected anthropic parameters: %+v", anthropic)
	}

	// Single system message lifted yields non-nil empty messages slice.
	onlySystem, err := ShapeRendered(FormatAnthropic, []Message{{Role: "system", Content: "Only system."}}, nil)
	if err != nil {
		t.Fatalf("anthropic single system: %v", err)
	}
	if onlySystem.System == nil || *onlySystem.System != "Only system." || onlySystem.Messages == nil || len(onlySystem.Messages) != 0 {
		t.Fatalf("expected lifted system and non-nil empty messages, got %+v", onlySystem)
	}
}
