package research

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResearchUpstreamRequestReplacesGoUserAgent(t *testing.T) {
	t.Parallel()
	researchReq := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/mcp/search", nil)
	researchReq.Header.Set("User-Agent", "Go-http-client/1.1")
	upResearch, err := buildResearchUpstreamRequest(t.Context(), researchReq, "https://api.z.ai/api/mcp/web_search_prime/mcp", []byte(`{}`), http.Header{"Authorization": {"Bearer k"}}, "", "")
	if err != nil {
		t.Fatalf("buildResearchUpstreamRequest: %v", err)
	}
	if ua := upResearch.Header.Get("User-Agent"); ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client") {
		t.Fatalf("research MCP leaked Go User-Agent: %q", ua)
	}
}

func TestCopyResearchUnaryResponseRefusesDroppedNotification(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/mcp/search", nil)
	rec := httptest.NewRecorder()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/unknown","params":{}}`)),
	}
	refused := false
	initialized := copyResearchUnaryResponse(rec, req, resp, "application/json", researchResponse{method: "tools/list", service: "web_search"}, func() {
		refused = true
		rec.WriteHeader(http.StatusBadGateway)
	})
	if initialized {
		t.Fatal("initialized = true, want false")
	}
	if !refused || rec.Code != http.StatusBadGateway {
		t.Fatalf("refused=%v status=%d, want true and %d (body=%q)", refused, rec.Code, http.StatusBadGateway, rec.Body.String())
	}
}
