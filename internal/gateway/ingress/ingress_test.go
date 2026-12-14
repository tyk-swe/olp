package ingress

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
)

type fakeAuth struct {
	authorities map[string]*keyauthority.Authority
}

func (f fakeAuth) Authenticate(secret string) (*keyauthority.Authority, error) {
	if a, ok := f.authorities[secret]; ok {
		return a, nil
	}
	return nil, errors.New("unknown key")
}

func (f fakeAuth) EndUserDigest(_ *string, identifier string) string {
	return "digest-" + identifier
}

func TestPresentedKeySupportsSurfaceSpecificLocations(t *testing.T) {
	t.Parallel()
	missing := "Provide an API key as a bearer token"

	bearer := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	bearer.Header.Set("Authorization", "Bearer sk-test")
	if key, err := PresentedKey(bearer); err != nil || key != "sk-test" {
		t.Fatalf("bearer PresentedKey = (%q, %v)", key, err)
	}

	bearer.Header.Del("Authorization")
	bearer.Header.Set("X-Api-Key", "  fallback  ")
	if key, err := PresentedKey(bearer); err != nil || key != "fallback" {
		t.Fatalf("X-Api-Key fallback = %q, %v", key, err)
	}
	anthropic := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", nil)
	anthropic.Header.Set("X-Api-Key", "  ant-key  ")
	if key, err := PresentedKey(anthropic); err != nil || key != "ant-key" {
		t.Fatalf("anthropic PresentedKey = (%q, %v)", key, err)
	}

	geminiHeader := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/models/g:generateContent", nil)
	geminiHeader.Header.Set("X-Goog-Api-Key", "gem-key")
	if key, err := PresentedKey(geminiHeader); err != nil || key != "gem-key" {
		t.Fatalf("gemini header PresentedKey = (%q, %v)", key, err)
	}

	geminiQuery := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/models/g:generateContent?key=query-key", nil)
	if key, err := PresentedKey(geminiQuery); err != nil || key != "query-key" {
		t.Fatalf("gemini query PresentedKey = (%q, %v)", key, err)
	}

	empty := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if _, err := PresentedKey(empty); err == nil || !strings.Contains(err.Message, missing) {
		t.Fatalf("missing PresentedKey error = %v", err)
	}
}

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

func TestBedrockPresentedKeyIgnoresSigV4Authorization(t *testing.T) {
	t.Parallel()
	signed := httptest.NewRequest(http.MethodPost, "/bedrock/model/x/converse", nil)
	signed.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=...")
	signed.Header.Set("X-OLP-API-Key", "olp-key")
	if key, err := bedrockPresentedKey(signed); err != nil || key != "olp-key" {
		t.Fatalf("signed bedrockPresentedKey = (%q, %v)", key, err)
	}

	sigOnly := httptest.NewRequest(http.MethodPost, "/bedrock/model/x/converse", nil)
	sigOnly.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=...")
	if _, err := bedrockPresentedKey(sigOnly); err == nil || !strings.Contains(err.Message, "X-OLP-API-Key") {
		t.Fatalf("SigV4-only bedrockPresentedKey error = %v", err)
	}

	bearer := httptest.NewRequest(http.MethodPost, "/bedrock/model/x/converse", nil)
	bearer.Header.Set("Authorization", "Bearer olp-bearer")
	if key, err := bedrockPresentedKey(bearer); err != nil || key != "olp-bearer" {
		t.Fatalf("bearer bedrockPresentedKey = (%q, %v)", key, err)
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

func TestReadBodyEnforcesMediaTypeEncodingAndBounds(t *testing.T) {
	t.Parallel()
	g := NewGate(fakeAuth{}, nil, nil, 8, time.Now)

	for _, typ := range []string{"multipart/form-data", "application/octet-stream", "text/x+json", "application/+json", "application/*+json", "application/jsonp", "application/vnd.api+json; bogus"} {
		wrongType := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
		wrongType.Header.Set("Content-Type", typ)
		if _, err := g.ReadBody(wrongType); err == nil || err.Status != http.StatusUnsupportedMediaType {
			t.Fatalf("media type %q error = %v", typ, err)
		}
	}

	plain := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"a":12345}`))
	plain.Header.Set("Content-Type", "application/json")
	if _, err := g.ReadBody(plain); err == nil || err.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized plain body error = %v", err)
	}

	var gzipped bytes.Buffer
	zw := gzip.NewWriter(&gzipped)
	if _, err := zw.Write([]byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	bomb := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(gzipped.Bytes()))
	bomb.Header.Set("Content-Type", "application/json")
	bomb.Header.Set("Content-Encoding", "gzip")
	if _, err := g.ReadBody(bomb); err == nil || err.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("gzip bomb error = %v", err)
	}

	unknownEnc := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
	unknownEnc.Header.Set("Content-Type", "application/json")
	unknownEnc.Header.Set("Content-Encoding", "lz4")
	if _, err := g.ReadBody(unknownEnc); err == nil || err.Status != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported encoding error = %v", err)
	}

	g2 := NewGate(fakeAuth{}, nil, nil, 64, time.Now)
	for _, typ := range []string{"", "text/plain", "text/json", "application/json; charset=utf-8", "Application/Vnd.Api+Json; charset=UTF-8"} {
		ok := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"a":1}`))
		if typ != "" {
			ok.Header.Set("Content-Type", typ)
		}
		data, err := g2.ReadBody(ok)
		if err != nil || string(data) != `{"a":1}` {
			t.Fatalf("ReadBody %q = (%q, %v)", typ, data, err)
		}
	}

	g3 := NewGate(fakeAuth{}, nil, nil, 8<<10, time.Now)
	for _, size := range []int{6 << 10, 9 << 10} {
		content := `{"a":"` + strings.Repeat("x", size) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(content))
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = 4 << 10
		body, err := g3.ReadBody(req)
		if size > 8<<10 {
			if err == nil || err.Status != http.StatusRequestEntityTooLarge {
				t.Fatalf("oversized body with shorter declared length: %v", err)
			}
		} else if err != nil || string(body) != content {
			t.Fatalf("body with shorter declared length: read %d bytes, error %v", len(body), err)
		}
	}
}

func TestIdentifyEndUserHeaderAndNativeSources(t *testing.T) {
	t.Parallel()
	headerSource := "header"
	nativeSource := "native"

	headerAuth := keyauthority.Authority{ID: "key-1", Policy: keyauthority.KeyPolicy{EndUserSource: &headerSource}}
	g := NewGate(fakeAuth{}, nil, nil, 4096, time.Now)

	noHeader := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if _, err := g.IdentifyEndUser(noHeader, headerAuth); err == nil {
		t.Fatal("IdentifyEndUser accepted missing header")
	}

	withHeader := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	withHeader.Header.Set("X-OLP-End-User", "user-123")
	resolved, err := g.IdentifyEndUser(withHeader, headerAuth)
	if err != nil || resolved.EndUserDigest != "digest-user-123" {
		t.Fatalf("header IdentifyEndUser = (%q, %v)", resolved.EndUserDigest, err)
	}

	nativeAuth := keyauthority.Authority{ID: "key-1", Policy: keyauthority.KeyPolicy{EndUserSource: &nativeSource}}
	openAIBody := `{"model":"m","messages":[],"safety_identifier":"end-user-9"}`
	nativeReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(openAIBody))
	nativeReq.Header.Set("Content-Type", "application/json")
	nativeResolved, err := g.IdentifyEndUser(nativeReq, nativeAuth)
	if err != nil || nativeResolved.EndUserDigest != "digest-end-user-9" {
		t.Fatalf("native IdentifyEndUser = (%q, %v)", nativeResolved.EndUserDigest, err)
	}

	secondReq := nativeReq.WithContext(context.WithValue(nativeReq.Context(), endUserIdentityKey{}, endUserIdentity{key: "key-1", digest: "cached-digest"}))
	cached, err := g.IdentifyEndUser(secondReq, nativeAuth)
	if err != nil || cached.EndUserDigest != "cached-digest" {
		t.Fatalf("cached IdentifyEndUser = (%q, %v)", cached.EndUserDigest, err)
	}

	anthropicBody := `{"model":"m","messages":[],"metadata":{"user_id":"ant-user-7"}}`
	antReq := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", strings.NewReader(anthropicBody))
	antReq.Header.Set("Content-Type", "application/json")
	antResolved, err := g.IdentifyEndUser(antReq, nativeAuth)
	if err != nil || antResolved.EndUserDigest != "digest-ant-user-7" {
		t.Fatalf("anthropic IdentifyEndUser = (%q, %v)", antResolved.EndUserDigest, err)
	}

	invalidNative := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
	invalidNative.Header.Set("Content-Type", "application/json")
	if _, err := g.IdentifyEndUser(invalidNative, nativeAuth); err == nil {
		t.Fatal("IdentifyEndUser accepted missing native identifier")
	}
}

func TestParseAttributionValuesEnforcesKeysAndPolicy(t *testing.T) {
	t.Parallel()
	authority := keyauthority.Authority{
		Policy: keyauthority.KeyPolicy{
			AllowedAttributionKeys:  []string{"team", "env"},
			AttributionDefaults:     map[string]string{"env": "prod"},
			RequiredAttributionKeys: []string{"team"},
		},
	}

	valid, err := ParseAttributionValues([]string{`{"team":"platform"}`}, authority)
	if err != nil || valid["team"] != "platform" || valid["env"] != "prod" {
		t.Fatalf("valid attribution = (%v, %v)", valid, err)
	}

	if labels, err := ParseAttributionValues([]string{`{"team":"a"}`, `{"team":"b"}`}, authority); err != nil || labels["team"] != "a" {
		t.Fatalf("first attribution header = %v, %v", labels, err)
	}
	if _, err := ParseAttributionValues([]string{`{"unknown":"x"}`}, authority); err == nil {
		t.Fatal("disallowed attribution key accepted")
	}
	if _, err := ParseAttributionValues([]string{`{"env":"dev"}`}, authority); err == nil || !strings.Contains(err.Message, "pinned") {
		t.Fatalf("pinned override error = %v", err)
	}
	if _, err := ParseAttributionValues([]string{`{"env":"prod"}`}, authority); err == nil || !strings.Contains(err.Message, "missing") {
		t.Fatalf("missing required attribution error = %v", err)
	}
	if _, err := ParseAttributionValues([]string{`{"team":123}`}, authority); err == nil {
		t.Fatal("non-string attribution value accepted")
	}
	if _, err := ParseAttributionValues([]string{`{"team":"a"} trailing`}, authority); err == nil {
		t.Fatal("trailing JSON content accepted")
	}
}

func TestParseObjectRequestRejectsNonObjectEnvelopes(t *testing.T) {
	t.Parallel()
	if _, err := ParseObjectRequest([]byte(`  {"a":1}  `), oif.Limits{}); err != nil {
		t.Fatalf("ParseObjectRequest rejected valid object: %v", err)
	}
	if _, err := ParseObjectRequest([]byte(`[1,2]`), oif.Limits{}); err == nil {
		t.Fatal("ParseObjectRequest accepted array")
	}
	if _, err := ParseObjectRequest([]byte(``), oif.Limits{}); err == nil {
		t.Fatal("ParseObjectRequest accepted empty body")
	}
}
