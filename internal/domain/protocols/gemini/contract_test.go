package gemini

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
)

type stubValidator struct{ err error }

func (v stubValidator) ValidateEndpoint(raw string) (*url.URL, error) {
	if v.err != nil {
		return nil, v.err
	}
	return url.Parse(raw)
}

func TestGeminiFileIDsAndURLs(t *testing.T) {
	t.Parallel()
	id, err := FileID("files/abc-123")
	if err != nil || id != "abc-123" {
		t.Fatalf("FileID = %q, %v", id, err)
	}
	for _, bad := range []string{"", "files/", "other/abc", "files/a/b"} {
		if _, err := FileID(bad); err == nil {
			t.Errorf("FileID(%q) succeeded, want error", bad)
		}
	}
	if !ValidFileID("gemini_file_0123456789abcdef0123456789abcdef") {
		t.Error("ValidFileID rejected valid local ID")
	}
	for _, bad := range []string{"", "gemini_file_short", "gemini_file_0123456789ABCDEF0123456789abcdef", "file_0123456789abcdef0123456789abcdef"} {
		if ValidFileID(bad) {
			t.Errorf("ValidFileID(%q) = true, want false", bad)
		}
	}

	const genURL = "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent"
	uploadEndpoint, err := UploadURL(genURL, "gemini-2.5-flash", stubValidator{})
	if err != nil || uploadEndpoint != "https://generativelanguage.googleapis.com/upload/v1beta/files" {
		t.Fatalf("UploadURL = %q, %v", uploadEndpoint, err)
	}
	if _, err := UploadURL(genURL, "other-model", stubValidator{}); err == nil {
		t.Error("UploadURL accepted mismatched model path")
	}
	if _, err := UploadURL(genURL, "gemini-2.5-flash", stubValidator{err: errors.New("denied")}); err == nil {
		t.Error("UploadURL ignored egress failure")
	}

	downloadEndpoint, err := DownloadURL(genURL, "abc/123")
	if err != nil || downloadEndpoint != "https://generativelanguage.googleapis.com/download/v1beta/files/abc%2F123:download?alt=media" {
		t.Fatalf("DownloadURL = %q, %v", downloadEndpoint, err)
	}

	if err := ValidateUploadURL("https://generativelanguage.googleapis.com/upload/v1beta/files?upload_id=1", genURL, stubValidator{}); err != nil {
		t.Fatalf("ValidateUploadURL rejected valid URL: %v", err)
	}
	for _, bad := range []string{
		"http://generativelanguage.googleapis.com/upload/v1beta/files",
		"https://evil.example/upload/v1beta/files",
		"https://user@generativelanguage.googleapis.com/upload/v1beta/files",
		"https://generativelanguage.googleapis.com/upload/v1beta/files#frag",
	} {
		if err := ValidateUploadURL(bad, genURL, stubValidator{}); err == nil {
			t.Errorf("ValidateUploadURL(%q) succeeded, want error", bad)
		}
	}
}

func TestGeminiUsageHelpers(t *testing.T) {
	t.Parallel()
	audio, image := UsageDetails([]LiveUsageDetail{
		{Modality: "AUDIO", TokenCount: 7},
		{Modality: "IMAGE", TokenCount: 11},
		{Modality: "VIDEO", TokenCount: 13},
		{Modality: "TEXT", TokenCount: 99},
	})
	if audio != 7 || image != 24 {
		t.Fatalf("UsageDetails = (%d, %d), want (7, 24)", audio, image)
	}
	satAudio, _ := UsageDetails([]LiveUsageDetail{
		{Modality: "AUDIO", TokenCount: estimate.MaxTokens},
		{Modality: "AUDIO", TokenCount: 5},
	})
	if satAudio != estimate.MaxTokens {
		t.Fatalf("saturated audio = %d, want %d", satAudio, estimate.MaxTokens)
	}

	u := ExtendedUsage(10, 5, new(int64(3)), new(int64(4)), new(int64(2)), new(int64(30)))
	if u == nil || u.InputTokens != 12 || u.OutputTokens != 9 || u.TotalTokens != 30 || u.CachedInputTokens == nil || *u.CachedInputTokens != 3 || u.ReasoningTokens == nil || *u.ReasoningTokens != 4 {
		t.Fatalf("ExtendedUsage = %+v", u)
	}
	if ExtendedUsage(10, 5, nil, new(int64(-1)), nil, nil) != nil {
		t.Fatal("ExtendedUsage accepted negative thoughts")
	}
}

func TestObserveLiveServerFrameUsageNormalization(t *testing.T) {
	t.Parallel()

	t.Run("omitted output defaults to zero", func(t *testing.T) {
		t.Parallel()
		frame, err := ObserveLiveServerFrame([]byte(`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10}}`), 4096)
		if err != nil {
			t.Fatalf("ObserveLiveServerFrame error: %v", err)
		}
		if frame.Usage == nil || frame.Usage.Input == nil || frame.Usage.Output == nil || frame.Usage.Total == nil {
			t.Fatalf("Usage = %+v, want non-nil Input, Output, Total", frame.Usage)
		}
		if *frame.Usage.Input != 10 || *frame.Usage.Output != 0 || *frame.Usage.Total != 10 {
			t.Fatalf("Usage = (in=%d, out=%d, total=%d), want (10, 0, 10)", *frame.Usage.Input, *frame.Usage.Output, *frame.Usage.Total)
		}
	})

	t.Run("thinking-only turn preserves thoughts with zero output", func(t *testing.T) {
		t.Parallel()
		frame, err := ObserveLiveServerFrame([]byte(`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":7,"totalTokenCount":17}}`), 4096)
		if err != nil {
			t.Fatalf("ObserveLiveServerFrame error: %v", err)
		}
		if frame.Usage == nil || frame.Usage.Input == nil || frame.Usage.Output == nil || frame.Usage.Thoughts == nil {
			t.Fatalf("Usage = %+v, want non-nil Input, Output, Thoughts", frame.Usage)
		}
		if *frame.Usage.Input != 10 || *frame.Usage.Output != 0 || *frame.Usage.Thoughts != 7 {
			t.Fatalf("Usage = (in=%d, out=%d, thoughts=%d), want (10, 0, 7)", *frame.Usage.Input, *frame.Usage.Output, *frame.Usage.Thoughts)
		}
		ext := ExtendedUsage(*frame.Usage.Input, *frame.Usage.Output, frame.Usage.Cached, frame.Usage.Thoughts, frame.Usage.ToolUse, frame.Usage.Total)
		if ext == nil || ext.InputTokens != 10 || ext.OutputTokens != 7 || ext.TotalTokens != 17 || ext.ReasoningTokens == nil || *ext.ReasoningTokens != 7 {
			t.Fatalf("ExtendedUsage = %+v, want in=10 out=7 total=17 reasoning=7", ext)
		}
	})

	t.Run("candidates fallback still takes precedence over zero default", func(t *testing.T) {
		t.Parallel()
		frame, err := ObserveLiveServerFrame([]byte(`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}}`), 4096)
		if err != nil {
			t.Fatalf("ObserveLiveServerFrame error: %v", err)
		}
		if frame.Usage == nil || frame.Usage.Output == nil || *frame.Usage.Output != 4 {
			t.Fatalf("Usage = %+v, want Output=4", frame.Usage)
		}
	})

	for _, tc := range []struct {
		name  string
		frame string
	}{
		{
			name:  "negative responseTokenCount",
			frame: `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"responseTokenCount":-1}}`,
		},
		{
			name:  "negative candidatesTokenCount",
			frame: `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":-1}}`,
		},
		{
			name:  "empty usageMetadata",
			frame: `{"serverContent":{"turnComplete":true},"usageMetadata":{}}`,
		},
		{
			name:  "missing promptTokenCount with total",
			frame: `{"serverContent":{"turnComplete":true},"usageMetadata":{"totalTokenCount":10}}`,
		},
		{
			name:  "missing promptTokenCount with thoughts",
			frame: `{"serverContent":{"turnComplete":true},"usageMetadata":{"thoughtsTokenCount":5}}`,
		},
		{
			name:  "cached exceeds prompt with omitted output",
			frame: `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":11}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame, err := ObserveLiveServerFrame([]byte(tc.frame), 4096)
			if err != nil {
				t.Fatalf("ObserveLiveServerFrame error: %v", err)
			}
			if frame.Usage != nil {
				t.Fatalf("Usage = %+v, want nil", frame.Usage)
			}
		})
	}
}

// Gemini Interactions response outputs and SSE event types from
// https://ai.google.dev/static/api/interactions.openapi.json, accessed 2026-11-28.
func TestParseInteractionResponse(t *testing.T) {
	t.Parallel()

	t.Run("completed response with outputs array", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"id":"int_123","status":"completed","outputs":[{"type":"text","text":"ok"}]}`)
		resp, err := ParseInteractionResponse(body, 4096)
		if err != nil {
			t.Fatalf("ParseInteractionResponse error: %v", err)
		}
		if resp.ID != "int_123" || resp.Status != "completed" {
			t.Fatalf("got ID=%q Status=%q, want int_123 / completed", resp.ID, resp.Status)
		}
	})

	t.Run("completed response without outputs is accepted", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"id":"int_123","status":"completed"}`)
		if _, err := ParseInteractionResponse(body, 4096); err != nil {
			t.Fatalf("ParseInteractionResponse error: %v", err)
		}
	})

	t.Run("completed response with non-array outputs is rejected", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"id":"int_123","status":"completed","outputs":{"type":"text"}}`)
		if _, err := ParseInteractionResponse(body, 4096); err == nil {
			t.Fatal("ParseInteractionResponse accepted non-array outputs, want error")
		}
	})

	t.Run("in_progress response is accepted", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"id":"int_123","status":"in_progress"}`)
		if _, err := ParseInteractionResponse(body, 4096); err != nil {
			t.Fatalf("ParseInteractionResponse error: %v", err)
		}
	})
}

func TestParseInteractionEvent(t *testing.T) {
	t.Parallel()

	t.Run("interaction.start and interaction.complete require bounded resource ID", func(t *testing.T) {
		t.Parallel()
		for _, eventType := range []string{"interaction.start", "interaction.complete"} {
			valid := []byte(`{"event_type":"` + eventType + `","interaction":{"id":"turn_1","status":"in_progress"}}`)
			ev, err := ParseInteractionEvent(valid, 4096)
			if err != nil || ev.Type != eventType || ev.ID != "turn_1" {
				t.Fatalf("ParseInteractionEvent(%s) = (%+v, %v), want ID=turn_1", eventType, ev, err)
			}

			missingID := []byte(`{"event_type":"` + eventType + `","interaction":{"status":"in_progress"}}`)
			if _, err := ParseInteractionEvent(missingID, 4096); err == nil {
				t.Fatalf("ParseInteractionEvent(%s) accepted missing ID, want error", eventType)
			}

			overlongID := []byte(`{"event_type":"` + eventType + `","interaction":{"id":"` + strings.Repeat("a", 513) + `"}}`)
			if _, err := ParseInteractionEvent(overlongID, 4096); err == nil {
				t.Fatalf("ParseInteractionEvent(%s) accepted overlong ID, want error", eventType)
			}
		}
	})

	t.Run("content and status events do not require interaction ID", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{
			`{"event_type":"content.start","index":0,"content":{"type":"text"}}`,
			`{"event_type":"content.delta","index":0,"delta":{"type":"text","text":"hi"}}`,
			`{"event_type":"content.stop","index":0}`,
			`{"event_type":"interaction.status_update","interaction_id":"turn_1","status":"in_progress"}`,
			`{"event_type":"error","error":{"code":"internal","message":"failed"}}`,
		} {
			if _, err := ParseInteractionEvent([]byte(body), 4096); err != nil {
				t.Fatalf("ParseInteractionEvent(%s) error: %v", body, err)
			}
		}
	})

	t.Run("mismatched interaction.id and interaction_id is rejected", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"event_type":"interaction.start","interaction_id":"turn_1","interaction":{"id":"turn_2"}}`)
		if _, err := ParseInteractionEvent(body, 4096); err == nil {
			t.Fatal("ParseInteractionEvent accepted mismatched IDs, want error")
		}
	})
}

func TestInteractionStreamAccept(t *testing.T) {
	t.Parallel()

	t.Run("valid full lifecycle with status update and content blocks", func(t *testing.T) {
		t.Parallel()
		stream := &InteractionStream{}
		events := []InteractionEvent{
			{Type: "interaction.start", ID: "turn_1"},
			{Type: "interaction.status_update", ID: "turn_1", Status: "in_progress"},
			{Type: "content.start"},
			{Type: "content.delta"},
			{Type: "content.delta"},
			{Type: "content.stop"},
			{Type: "content.start"},
			{Type: "content.stop"},
			{Type: "interaction.complete", ID: "turn_1", Status: "completed"},
		}
		for i, ev := range events {
			if err := stream.Accept(ev); err != nil {
				t.Fatalf("step %d (%s) unexpected error: %v", i, ev.Type, err)
			}
		}
		if !stream.Created || stream.Content || !stream.Done || stream.ID != "turn_1" {
			t.Fatalf("unexpected final state: %+v", stream)
		}
	})

	t.Run("valid lifecycle ending with error", func(t *testing.T) {
		t.Parallel()
		stream := &InteractionStream{}
		for _, ev := range []InteractionEvent{
			{Type: "interaction.start", ID: "turn_1"},
			{Type: "error"},
		} {
			if err := stream.Accept(ev); err != nil {
				t.Fatalf("Accept(%s) error: %v", ev.Type, err)
			}
		}
		if !stream.Done {
			t.Fatalf("expected Done=true, got %+v", stream)
		}
	})

	t.Run("resumed mid-content stream starting on content.delta", func(t *testing.T) {
		t.Parallel()
		stream := &InteractionStream{ID: "turn_1", Created: true, Resumed: true}
		for _, ev := range []InteractionEvent{
			{Type: "content.delta"},
			{Type: "content.stop"},
			{Type: "interaction.complete", ID: "turn_1"},
		} {
			if err := stream.Accept(ev); err != nil {
				t.Fatalf("Accept(%s) error: %v", ev.Type, err)
			}
		}
		if !stream.Done || stream.Content {
			t.Fatalf("unexpected final state: %+v", stream)
		}
	})

	t.Run("resumed mid-content stream starting on content.stop", func(t *testing.T) {
		t.Parallel()
		stream := &InteractionStream{ID: "turn_1", Created: true, Resumed: true}
		for _, ev := range []InteractionEvent{
			{Type: "content.stop"},
			{Type: "interaction.complete", ID: "turn_1"},
		} {
			if err := stream.Accept(ev); err != nil {
				t.Fatalf("Accept(%s) error: %v", ev.Type, err)
			}
		}
		if !stream.Done || stream.Content {
			t.Fatalf("unexpected final state: %+v", stream)
		}
	})

	t.Run("resumed stream rejects unclosed content at termination", func(t *testing.T) {
		t.Parallel()
		stream := &InteractionStream{ID: "turn_1", Created: true, Resumed: true}
		if err := stream.Accept(InteractionEvent{Type: "content.delta"}); err != nil {
			t.Fatalf("Accept(content.delta) error: %v", err)
		}
		if err := stream.Accept(InteractionEvent{Type: "interaction.complete", ID: "turn_1"}); err == nil {
			t.Fatal("expected error when terminating resumed stream with unclosed content")
		}
	})

	invalidCases := []struct {
		name   string
		events []InteractionEvent
	}{
		{
			name:   "legacy interaction.created is rejected",
			events: []InteractionEvent{{Type: "interaction.created", ID: "turn_1"}},
		},
		{
			name:   "non-start first event is rejected",
			events: []InteractionEvent{{Type: "content.start"}},
		},
		{
			name: "duplicate interaction.start is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "interaction.start", ID: "turn_1"},
			},
		},
		{
			name: "overlapping content.start is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "content.start"},
				{Type: "content.start"},
			},
		},
		{
			name: "content.delta without open content is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "content.delta"},
			},
		},
		{
			name: "content.stop without open content is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "content.stop"},
			},
		},
		{
			name: "interaction.complete during open content is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "content.start"},
				{Type: "interaction.complete", ID: "turn_1"},
			},
		},
		{
			name: "error during open content is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "content.start"},
				{Type: "error"},
			},
		},
		{
			name: "event after interaction.complete is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "interaction.complete", ID: "turn_1"},
				{Type: "interaction.status_update", ID: "turn_1"},
			},
		},
		{
			name: "event after error is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "error"},
				{Type: "interaction.complete", ID: "turn_1"},
			},
		},
		{
			name: "resource identity change mid-stream is rejected",
			events: []InteractionEvent{
				{Type: "interaction.start", ID: "turn_1"},
				{Type: "interaction.complete", ID: "turn_2"},
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stream := &InteractionStream{}
			var err error
			for _, ev := range tc.events {
				err = stream.Accept(ev)
				if err != nil {
					break
				}
			}
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
