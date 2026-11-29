package geminilifecycle

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const localFilePrefix = "gemini_file_"

type EndpointValidator interface {
	ValidateEndpoint(string) (*url.URL, error)
}

func FileID(name string) (string, error) {
	prefix, id, ok := strings.Cut(name, "/")
	if !ok || prefix != "files" || id == "" || strings.Contains(id, "/") {
		return "", fmt.Errorf("invalid Gemini file name")
	}
	return id, nil
}

func ValidFileID(value string) bool {
	raw, ok := strings.CutPrefix(value, localFilePrefix)
	if !ok || len(raw) != 32 {
		return false
	}
	for i := range len(raw) {
		c := raw[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func origin(generateURL string) (*url.URL, string, error) {
	parsed, err := url.Parse(generateURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, "", errors.New("Gemini GenerateContent endpoint is malformed")
	}
	return parsed, parsed.Scheme + "://" + parsed.Host, nil
}

func UploadURL(generateURL, providerModel string, egress EndpointValidator) (string, error) {
	parsed, base, err := origin(generateURL)
	if err != nil {
		return "", err
	}
	suffix := "/models/" + url.PathEscape(providerModel) + ":generateContent"
	if !strings.HasSuffix(parsed.EscapedPath(), suffix) {
		return "", errors.New("Gemini GenerateContent path is not recognized")
	}
	endpoint := base + "/upload/v1beta/files"
	if _, err := egress.ValidateEndpoint(endpoint); err != nil {
		return "", err
	}
	return endpoint, nil
}

func DownloadURL(generateURL, fileID string) (string, error) {
	_, base, err := origin(generateURL)
	if err != nil {
		return "", err
	}
	return base + "/download/v1beta/files/" + url.PathEscape(fileID) + ":download?alt=media", nil
}

func ValidateUploadURL(uploadURL, providerEndpoint string, egress EndpointValidator) error {
	upload, err := url.Parse(uploadURL)
	if err != nil || upload.Scheme != "https" || upload.Host == "" || upload.User != nil || upload.Fragment != "" {
		return errors.New("Gemini resumable upload URL must be an absolute HTTPS URL")
	}
	provider, err := url.Parse(providerEndpoint)
	if err != nil || !strings.EqualFold(upload.Host, provider.Host) {
		return errors.New("Gemini resumable upload URL host differs from the provider")
	}
	validationURL := *upload
	validationURL.RawQuery, validationURL.ForceQuery = "", false
	if _, err := egress.ValidateEndpoint(validationURL.String()); err != nil {
		return errors.New("Gemini resumable upload URL is outside egress policy")
	}
	return nil
}

func UsageDetails(detail []LiveUsageDetail) (audio, image int64) {
	for _, entry := range detail {
		switch entry.Modality {
		case "AUDIO":
			audio = addBounded(audio, entry.TokenCount)
		case "IMAGE", "VIDEO":
			image = addBounded(image, entry.TokenCount)
		}
	}
	return audio, image
}

func ExtendedUsage(input, output int64, cached, thoughts, toolUse, total *int64) *wire.Usage {
	for _, v := range []*int64{thoughts, toolUse, total} {
		if v != nil && *v < 0 {
			return nil
		}
	}
	in := addOptional(input, toolUse)
	out := addOptional(output, thoughts)
	return &wire.Usage{
		InputTokens:       in,
		OutputTokens:      out,
		TotalTokens:       maxOptional(addBounded(in, out), total),
		CachedInputTokens: cached,
		ReasoningTokens:   copyOptional(thoughts),
	}
}

func addOptional(base int64, extra *int64) int64 {
	if extra == nil {
		return base
	}
	return addBounded(base, *extra)
}

func maxOptional(base int64, extra *int64) int64 {
	if extra == nil {
		return base
	}
	return max(base, *extra)
}

func copyOptional(value *int64) *int64 {
	if value == nil {
		return nil
	}
	return new(*value)
}

func addBounded(a, b int64) int64 {
	if a > estimate.MaxTokens-b {
		return estimate.MaxTokens
	}
	return a + b
}
