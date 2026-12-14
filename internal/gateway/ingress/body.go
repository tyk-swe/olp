package ingress

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

type replayedBody struct {
	*bytes.Reader
	decoded []byte
}

func (replayedBody) Close() error { return nil }

func isJSONContentType(value string) bool {
	if strings.TrimSpace(value) == "" || value == "application/json" || value == "application/json; charset=utf-8" || value == "application/json;charset=utf-8" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return false
	}
	if mediaType == "text/plain" || mediaType == "text/json" {
		return true
	}
	subtype, application := strings.CutPrefix(mediaType, "application/")
	name, suffix := strings.CutSuffix(subtype, "+json")
	return application && (subtype == "json" || suffix && name != "" && !strings.Contains(name, "*"))
}

// ReadBody bounds both the encoded and decoded body before parsing.
func (g *Gate) ReadBody(r *http.Request) ([]byte, *fault.Error) {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		return nil, &fault.Error{Status: http.StatusUnsupportedMediaType, Type: "invalid_request_error", Code: "unsupported_media_type", Message: "Use application/json, text/plain, or an application media type ending in +json."}
	}
	if replayed, ok := r.Body.(*replayedBody); ok && replayed.decoded != nil {
		if int64(len(replayed.decoded)) > g.maxBody {
			return nil, BodyTooLarge()
		}
		return replayed.decoded, nil
	}
	limit := g.maxBody
	encoded := &io.LimitedReader{R: r.Body, N: limit + 1}
	var reader io.Reader = encoded
	encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	compressed := encoding != "" && encoding != "identity"
	if compressed {
		decoder, err := httpwire.OpenDecoder(encoded, encoding, limit)
		if errors.Is(err, httpwire.ErrEncodingUnsupported) {
			return nil, &fault.Error{Status: http.StatusUnsupportedMediaType, Type: "invalid_request_error", Code: "unsupported_content_encoding", Message: "Only identity, gzip, deflate, br, and zstd request encodings are supported."}
		}
		if encoded.N == 0 {
			return nil, BodyTooLarge()
		}
		if err != nil {
			return nil, BodyReadError(err)
		}
		defer func() { _ = decoder.Close() }()
		reader = io.LimitReader(decoder, limit+1)
	}
	data, err := readJSONBody(reader, compressed, r.ContentLength, limit)
	if encoded.N == 0 || int64(len(data)) > limit {
		return nil, BodyTooLarge()
	}
	if err != nil {
		return nil, BodyReadError(err)
	}
	if measured, ok := r.Body.(*MeasuredBody); ok {
		measured.Decoded = int64(len(data))
	}
	return data, nil
}

func readJSONBody(reader io.Reader, compressed bool, length, limit int64) ([]byte, error) {
	if compressed || length <= 0 || length > min(64<<10, limit) {
		return io.ReadAll(reader)
	}
	var body bytes.Buffer
	body.Grow(int(length) + 1)
	_, err := body.ReadFrom(reader)
	return body.Bytes(), err
}

func BodyTooLarge() *fault.Error {
	return &fault.Error{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "request_too_large", Message: "The request body exceeds the configured limit."}
}

func BodyReadError(err error) *fault.Error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return &fault.Error{Status: http.StatusRequestTimeout, Type: "invalid_request_error", Code: "request_timeout", Message: "The request body was not received within the deadline."}
	}
	return fault.InvalidRequest("invalid_request", "The request body could not be read.", nil)
}

// ParseObjectRequest rejects an invalid envelope before allocating its source
// index. Accepted native source, including whitespace, remains unchanged.
func ParseObjectRequest(body []byte, bounds oif.Limits) (oif.Document, error) {
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
		return oif.Document{}, &oif.SourceError{Code: "expected_object"}
	}
	return ParseJSON(body, bounds)
}

func ParseJSON(body []byte, bounds oif.Limits) (oif.Document, error) {
	limits := bounds
	limits.AllowDuplicateKeys = true
	return oif.ParseJSON(body, limits)
}

// MeasuredBody counts ingress bytes only when a pinned release has route body
// limits. It retains no content. Decoded JSON and declared lengths are checked
// independently so gzip and chunked uploads cannot evade the bound.
type MeasuredBody struct {
	io.ReadCloser
	read, Declared, Decoded int64
}

func (b *MeasuredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	return n, err
}

func (b *MeasuredBody) Size() int64 {
	if b == nil {
		return 0
	}
	return max(b.read, b.Declared, b.Decoded)
}
