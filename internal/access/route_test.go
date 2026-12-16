package access

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/httpwire"
	client "github.com/tyk-swe/olp/management"
)

func TestPresentedInferenceKeyShapes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		want   bool
	}{
		{"api key", "Bearer olp_abc123_secret", true},
		{"scheme case", "bearer olp_abc123_secret", true},
		{"padded token", "Bearer   olp_abc123_secret  ", true},
		{"jwt shape", "Bearer eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJ4In0.c2ln", true},
		{"missing header", "", false},
		{"other scheme", "Basic olp_abc123_secret", false},
		{"bare scheme", "Bearer", false},
		{"empty token", "Bearer    ", false},
		{"opaque token", "Bearer session-token", false},
		{"single dot", "Bearer a.b", false},
		{"empty segments", "Bearer ..", false},
		{"leading dot", "Bearer .a.b", false},
		{"trailing dot", "Bearer a.b.", false},
		{"hollow middle", "Bearer a..b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := http.NewRequest("GET", "https://example.test/", nil)
			if tc.header != "" {
				r.Header.Set("Authorization", tc.header)
			}
			if got := presentedInferenceKey(r); got != tc.want {
				t.Fatalf("presentedInferenceKey(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

func TestOpenAPIDelivery(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	RegisterOpenAPI(mux)
	request := func(coding, match string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/openapi.json", nil)
		req.Header.Set("Accept-Encoding", coding)
		req.Header.Set("If-None-Match", match)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Header().Get("Cache-Control") != "public, no-cache" || res.Header().Get("Vary") != "Accept-Encoding" || res.Header().Get("ETag") == "" {
			t.Fatalf("unexpected contract headers %v", res.Header())
		}
		return res
	}
	for _, coding := range []string{"", "br", "gzip"} {
		res := request(coding, "")
		if res.Code != 200 || res.Header().Get("Content-Encoding") != coding || res.Header().Get("Content-Length") != strconv.Itoa(res.Body.Len()) {
			t.Fatalf("unexpected %q response %d %v", coding, res.Code, res.Header())
		}
		decoded, err := httpwire.Decode(res.Body, coding, int64(len(client.Document)))
		if err != nil || !bytes.Equal(decoded, client.Document) {
			t.Fatalf("contract changed with %q, decode error %v", coding, err)
		}
		tag := res.Header().Get("ETag")
		cached := request("", tag)
		if cached.Code != 304 || cached.Body.Len() != 0 || cached.Header().Get("ETag") != tag {
			t.Errorf("revalidating %q got %d %v", coding, cached.Code, cached.Header())
		}
	}
}
