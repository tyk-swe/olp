package upstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type partRecord struct {
	Name        string `json:"name"`
	Filename    string `json:"filename,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Text        string `json:"text,omitempty"`
	Digest      string `json:"digest,omitempty"`
}

type Request struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   string            `json:"query,omitempty"`
	Headers map[string]string `json:"headers"`
	JSON    json.RawMessage   `json:"json,omitempty"`
	Parts   []partRecord      `json:"parts,omitempty"`
	Digest  string            `json:"digest,omitempty"`
}

func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]) + "/" + strconv.Itoa(len(b))
}

func NormalizeJSON(raw []byte, upstream string) (json.RawMessage, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(strings.ReplaceAll(string(out), upstream, "{upstream}")), true
}

func RecordRequest(t *testing.T, r *http.Request, upstream string) Request {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read upstream body: %v", err)
	}
	headers := map[string]string{}
	for name, values := range r.Header {
		switch name {
		case "Accept-Encoding", "User-Agent", "Content-Length", "Traceparent", "Tracestate":
			continue
		}
		headers[name] = strings.Join(values, ",")
	}
	got := Request{Method: r.Method, Path: strings.TrimPrefix(r.URL.Path, "/a"), Query: r.URL.RawQuery, Headers: headers}
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case mediaType == "multipart/form-data":
		headers["Content-Type"] = mediaType
		reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("read upstream multipart: %v", err)
				break
			}
			content, readErr := io.ReadAll(part)
			if readErr != nil {
				t.Errorf("read upstream multipart field %q: %v", part.FormName(), readErr)
				break
			}
			recorded := partRecord{Name: part.FormName(), Filename: part.FileName(), ContentType: part.Header.Get("Content-Type")}
			if part.FileName() == "" {
				recorded.Text = string(content)
			} else {
				recorded.Digest = Digest(content)
			}
			got.Parts = append(got.Parts, recorded)
		}
	case len(raw) == 0:
	default:
		if normalized, ok := NormalizeJSON(raw, upstream); ok {
			got.JSON = normalized
		} else {
			got.Digest = Digest(raw)
		}
	}
	return got
}
