package geminilifecycle

import (
	"encoding/json"
	"errors"
	"net/url"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
)

func TestInteractionRequestReportsItsReplyBound(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		want   int64
	}{
		"bounded":      {config: `,"generation_config":{"max_output_tokens":256}`, want: 256},
		"no config":    {},
		"no bound":     {config: `,"generation_config":{"temperature":0.2}`},
		"not positive": {config: `,"generation_config":{"max_output_tokens":0}`},
		"fractional":   {config: `,"generation_config":{"max_output_tokens":1.5}`},
		"not a number": {config: `,"generation_config":{"max_output_tokens":"256"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := []byte(`{"model":"route","input":"hello"` + tc.config + `}`)
			request, err := ParseInteractionRequest(body, len(body))
			if err != nil {
				t.Fatal(err)
			}
			if request.MaxOutputTokens != tc.want {
				t.Fatalf("MaxOutputTokens = %d, want %d", request.MaxOutputTokens, tc.want)
			}
		})
	}
}

func TestLiveServerFrameReportsOnlyTrustworthyUsage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ usage, want string }{
		"response counts": {`{"promptTokenCount":10,"responseTokenCount":5,"candidatesTokenCount":9,"cachedContentTokenCount":10}`,
			`{"input":10,"output":5}`},
		"candidates stand in for the response": {`{"promptTokenCount":10,"candidatesTokenCount":5,"candidatesTokensDetails":[{"modality":"AUDIO","tokenCount":5}]}`,
			`{"input":10,"output":5,"details":[{"modality":"AUDIO","tokenCount":5}]}`},
		"input missing":       {`{"responseTokenCount":5}`, `{}`},
		"output missing":      {`{"promptTokenCount":10}`, `{}`},
		"negative thoughts":   {`{"promptTokenCount":10,"responseTokenCount":5,"thoughtsTokenCount":-1}`, `{}`},
		"negative detail":     {`{"promptTokenCount":10,"responseTokenCount":5,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":-1}]}`, `{}`},
		"cached above input":  {`{"promptTokenCount":10,"responseTokenCount":5,"cachedContentTokenCount":11}`, `{}`},
		"fractional count":    {`{"promptTokenCount":10.5,"responseTokenCount":5}`, `{}`},
		"count sent as text":  {`{"promptTokenCount":"10","responseTokenCount":5}`, `{}`},
		"zero counts are set": {`{"promptTokenCount":0,"responseTokenCount":0}`, `{"input":0,"output":0}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			frame, err := ObserveLiveServerFrame([]byte(`{"serverContent":{"turnComplete":true},"usageMetadata":`+tc.usage+`}`), 1<<16)
			if err != nil || !frame.TurnComplete {
				t.Fatalf("frame = %+v, %v", frame, err)
			}
			var observed struct {
				Input   *int64            `json:"input,omitempty"`
				Output  *int64            `json:"output,omitempty"`
				Details []LiveUsageDetail `json:"details,omitempty"`
			}
			if u := frame.Usage; u != nil {
				observed.Input, observed.Output, observed.Details = u.Input, u.Output, u.ResponseDetails
			}
			encoded, err := json.Marshal(observed)
			if err != nil || string(encoded) != tc.want {
				t.Fatalf("usage = %s, want %s, %v", encoded, tc.want, err)
			}
		})
	}
}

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
