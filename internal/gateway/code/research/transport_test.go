package research

import (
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
