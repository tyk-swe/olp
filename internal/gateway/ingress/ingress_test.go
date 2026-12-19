package ingress

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGeminiClientKeyPrecedence(t *testing.T) {
	t.Parallel()
	twoForms := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/models/g:generateContent?key=query-key", nil)
	twoForms.Header.Set("X-Goog-Api-Key", "gem-key")
	if key, err := GeminiClientKey(twoForms); err != nil || key != "gem-key" {
		t.Fatalf("two-form GeminiClientKey = (%q, %v), want gem-key", key, err)
	}

	repeated := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/models/g:generateContent?key=a&key=b", nil)
	if _, err := GeminiClientKey(repeated); err == nil {
		t.Fatalf("repeated query GeminiClientKey error = %v", err)
	}

	extraQuery := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/models/g:generateContent?key=a&prettyPrint=true&alt=sse", nil)
	if key, err := GeminiClientKey(extraQuery); err != nil || key != "a" {
		t.Fatalf("GeminiClientKey with extra query = (%q, %v)", key, err)
	}

	repeatedAuth := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/models/g:generateContent", nil)
	repeatedAuth.Header.Add("Authorization", "Bearer a")
	repeatedAuth.Header.Add("Authorization", "Bearer b")
	if key, err := GeminiClientKey(repeatedAuth); err != nil || key != "a" {
		t.Fatalf("first bearer key = %q, %v", key, err)
	}
}

func TestTaskCapabilityEndpointAllowlist(t *testing.T) {
	t.Parallel()
	allowed := []string{"/v1/chat/completions", "/v1/responses", "/anthropic/v1/messages", "/gemini/v1beta/models/g:generateContent", "/gemini/v1beta/models/g:streamGenerateContent"}
	for _, path := range allowed {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		if !taskCapabilityEndpoint(r) {
			t.Errorf("taskCapabilityEndpoint rejected allowed path %s", path)
		}
	}
	denied := []string{"/v1/files", "/gemini/v1beta/models/g:countTokens", "/v1/chat/completions/extra"}
	for _, path := range denied {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		if taskCapabilityEndpoint(r) {
			t.Errorf("taskCapabilityEndpoint accepted denied path %s", path)
		}
	}
	get := httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil)
	if taskCapabilityEndpoint(get) {
		t.Fatal("taskCapabilityEndpoint accepted non-POST method")
	}
}
