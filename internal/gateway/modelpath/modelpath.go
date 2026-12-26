package modelpath

import (
	"errors"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

var (
	ErrInvalidSlug      = errors.New("invalid model slug")
	ErrUnknownOperation = errors.New("unknown operation")
)

const (
	BedrockConverse       = "converse"
	BedrockConverseStream = "converse-stream"
	BedrockInvoke         = "invoke"
	BedrockInvokeStream   = "invoke-with-response-stream"
)

// ParseSlug validates a model or route slug captured from a multi-segment
// http.ServeMux wildcard, rejecting empty values, path traversal, trailing
// slashes, and empty or dot path segments.
func ParseSlug(raw string) (string, bool) {
	if raw == "" || !ids.ValidRouteSlug(raw) {
		return "", false
	}
	if strings.HasSuffix(raw, "/") || strings.Contains(raw, "..") {
		return "", false
	}
	for segment := range strings.SplitSeq(raw, "/") {
		if segment == "" || segment == "." {
			return "", false
		}
	}
	return raw, true
}

// ParseGeminiAction splits a multi-segment Gemini models/{action...} capture
// into a validated model slug and trailing action name separated by the last
// colon.
func ParseGeminiAction(raw string) (slug, action string, ok bool) {
	sep := strings.LastIndexByte(raw, ':')
	if sep <= 0 || sep == len(raw)-1 {
		return "", "", false
	}
	model, op := raw[:sep], raw[sep+1:]
	if strings.Contains(op, "/") {
		return "", "", false
	}
	slug, ok = ParseSlug(model)
	if !ok {
		return "", "", false
	}
	return slug, op, true
}

// ParseBedrockOperation splits a multi-segment Bedrock model/{path...} capture
// into a validated model slug and one of the supported trailing Bedrock
// operations.
func ParseBedrockOperation(raw string) (slug, op string, err error) {
	sep := strings.LastIndexByte(raw, '/')
	if sep <= 0 || sep == len(raw)-1 {
		return "", "", ErrUnknownOperation
	}
	model, suffix := raw[:sep], raw[sep+1:]
	switch suffix {
	case BedrockConverse, BedrockConverseStream, BedrockInvoke, BedrockInvokeStream:
	default:
		return "", "", ErrUnknownOperation
	}
	slug, ok := ParseSlug(model)
	if !ok {
		return "", "", ErrInvalidSlug
	}
	return slug, suffix, nil
}
