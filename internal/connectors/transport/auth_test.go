package transport

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func unset(string) string { return "" }

const credential = "sk-fixture-credential-0123456789"

func upstreamRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	return httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"input":"hello"}`))
}

func sent(r *http.Request) string {
	var out strings.Builder
	out.WriteString(r.URL.String())
	if err := r.Header.Write(&out); err != nil {
		panic(err)
	}
	return out.String()
}

func TestApplyRefusesCredentialsItCannotSendSafely(t *testing.T) {
	auth := NewAuth(&egress.Policy{}, unset)
	aws := connectors.Config{Kind: "bedrock", AuthMode: "static", ProfileID: "bedrock-converse", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-east-1"}
	cases := map[string]struct {
		config connectors.Config
		secret string
	}{
		"an empty API key":                      {connectors.Config{Kind: "openai", AuthMode: "api_key", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, ""},
		"an API key that ends its header":       {connectors.Config{Kind: "openai", AuthMode: "api_key", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, credential + "\r\nX-Forged: 1"},
		"an API key with a NUL":                 {connectors.Config{Kind: "anthropic", AuthMode: "api_key", ProfileID: "anthropic-messages", ProfileRevision: connectors.ProfileRevision}, credential + "\x00"},
		"an auth mode nobody implements":        {connectors.Config{Kind: "openai", AuthMode: "telepathy", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, credential},
		"no auth mode":                          {connectors.Config{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, credential},
		"headers missing a declared name":       {connectors.Config{Kind: "openai", AuthMode: "headers", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision, CredentialHeaders: []string{"X-Tenant-Key"}}, `{"X-Other":"x"}`},
		"AWS keys with an unknown field":        {aws, `{"access_key_id":"AKIDFIXTURE000000001","secret_access_key":"` + credential + `","role":"admin"}`},
		"AWS keys followed by more data":        {aws, `{"access_key_id":"AKIDFIXTURE000000001","secret_access_key":"` + credential + `"}{}`},
		"an AWS key too short to be one":        {aws, `{"access_key_id":"AKID","secret_access_key":"` + credential + `"}`},
		"an AWS key with a space in it":         {aws, `{"access_key_id":"AKIDFIXTURE 00000001","secret_access_key":"` + credential + `"}`},
		"a caller using the gateway's AWS role": {connectors.Config{Kind: "bedrock", AuthMode: "default_chain", ProfileID: "bedrock-converse", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-east-1", CredentialSource: "caller"}, ""},
		"a caller using the gateway's identity": {connectors.Config{Kind: "azure_openai", AuthMode: "azure_default", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision, CredentialSource: "caller"}, ""},
		"a caller credential on a plugin":       {connectors.Config{Kind: connectors.KindPlugin, AuthMode: "api_key", CredentialSource: "caller"}, credential},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			request := upstreamRequest(t, "https://upstream.example/v1/responses")
			_, err := auth.Apply(t.Context(), request, c.config, []byte(c.secret), nil)
			if !errors.Is(err, connectors.ErrCredentialRejected) || !errors.Is(err, connectors.ErrAuthentication) {
				t.Fatalf("got %v, want a rejected credential", err)
			}
			if strings.Contains(sent(request), credential) || request.Header.Get("Authorization") != "" || request.Header.Get("X-Forged") != "" {
				t.Fatalf("the refused request still carries a credential: %v", request.Header)
			}
		})
	}
}

func signedHeaders(auth string) []string {
	_, rest, found := strings.Cut(auth, "SignedHeaders=")
	if !found {
		return nil
	}
	list, _, _ := strings.Cut(rest, ",")
	return strings.Split(list, ";")
}

func TestApplyAWSStorageContentSHA256(t *testing.T) {
	// Amazon S3 SigV4 header-based auth requires x-amz-content-sha256 on every request, checked December 29, 2026: https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-header-based-auth.html
	auth := NewAuth(&egress.Policy{}, unset)
	secret := []byte(`{"access_key_id":"AKIDFIXTURE000000001","secret_access_key":"` + credential + `"}`)

	for _, tc := range []struct {
		name   string
		method string
		body   []byte
	}{
		{"non-empty body", http.MethodPut, []byte(`{"event":"usage"}` + "\n")},
		{"empty slice body", http.MethodPut, []byte{}},
		{"nil body", http.MethodGet, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "https://bucket.s3.us-east-1.amazonaws.com/export/part.jsonl", strings.NewReader(string(tc.body)))
			if _, err := auth.ApplyAWSStorage(t.Context(), req, "us-east-1", connectors.AuthStatic, secret, tc.body); err != nil {
				t.Fatalf("ApplyAWSStorage failed: %v", err)
			}
			sum := sha256.Sum256(tc.body)
			wantDigest := hex.EncodeToString(sum[:])
			if got := req.Header.Get("X-Amz-Content-Sha256"); got != wantDigest {
				t.Errorf("X-Amz-Content-Sha256 = %q, want %q", got, wantDigest)
			}
			if headers := signedHeaders(req.Header.Get("Authorization")); !slices.Contains(headers, "x-amz-content-sha256") {
				t.Errorf("SignedHeaders %v does not include x-amz-content-sha256", headers)
			}
		})
	}

	t.Run("re-signing replaces header without duplicating", func(t *testing.T) {
		body := []byte("retry-payload")
		req := httptest.NewRequest(http.MethodPut, "https://bucket.s3.us-east-1.amazonaws.com/export/part.jsonl", strings.NewReader(string(body)))
		for range 2 {
			if _, err := auth.ApplyAWSStorage(t.Context(), req, "us-east-1", connectors.AuthStatic, secret, body); err != nil {
				t.Fatalf("ApplyAWSStorage failed: %v", err)
			}
		}
		values := req.Header.Values("X-Amz-Content-Sha256")
		sum := sha256.Sum256(body)
		wantDigest := hex.EncodeToString(sum[:])
		if len(values) != 1 || values[0] != wantDigest {
			t.Errorf("X-Amz-Content-Sha256 values = %v, want [%q]", values, wantDigest)
		}
	})
}

func TestApplyAWSSigningContentSHA256(t *testing.T) {
	// Amazon S3 SigV4 header-based auth requires x-amz-content-sha256 on every request, checked December 29, 2026: https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-header-based-auth.html
	auth := NewAuth(&egress.Policy{}, unset)
	secret := []byte(`{"access_key_id":"AKIDFIXTURE000000001","secret_access_key":"` + credential + `"}`)

	t.Run("s3 signing service sets and signs X-Amz-Content-Sha256", func(t *testing.T) {
		cfg := connectors.Config{
			Kind:            "bedrock",
			AuthMode:        connectors.AuthStatic,
			ProfileID:       "bedrock-converse",
			ProfileRevision: connectors.ProfileRevision,
			CloudRegion:     "us-east-1",
			SigningService:  "s3",
		}
		req := httptest.NewRequest(http.MethodGet, "https://bucket.s3.us-east-1.amazonaws.com/batch/output.jsonl", nil)
		if _, err := auth.Apply(t.Context(), req, cfg, secret, nil); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		sum := sha256.Sum256(nil)
		wantDigest := hex.EncodeToString(sum[:])
		if got := req.Header.Get("X-Amz-Content-Sha256"); got != wantDigest {
			t.Errorf("X-Amz-Content-Sha256 = %q, want %q", got, wantDigest)
		}
		if headers := signedHeaders(req.Header.Get("Authorization")); !slices.Contains(headers, "x-amz-content-sha256") {
			t.Errorf("SignedHeaders %v does not include x-amz-content-sha256", headers)
		}
	})

	for _, tc := range []struct {
		name           string
		signingService string
		target         string
	}{
		{"bedrock", "", "https://bedrock-runtime.us-east-1.amazonaws.com/model/test/converse"},
		{"polly", "polly", "https://polly.us-east-1.amazonaws.com/v1/speech"},
	} {
		t.Run("non-s3 service "+tc.name+" omits X-Amz-Content-Sha256", func(t *testing.T) {
			cfg := connectors.Config{
				Kind:            "bedrock",
				AuthMode:        connectors.AuthStatic,
				ProfileID:       "bedrock-converse",
				ProfileRevision: connectors.ProfileRevision,
				CloudRegion:     "us-east-1",
				SigningService:  tc.signingService,
			}
			body := []byte(`{"input":"hello"}`)
			req := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader(string(body)))
			if _, err := auth.Apply(t.Context(), req, cfg, secret, body); err != nil {
				t.Fatalf("Apply failed: %v", err)
			}
			if got := req.Header.Get("X-Amz-Content-Sha256"); got != "" {
				t.Errorf("X-Amz-Content-Sha256 = %q, want empty", got)
			}
			if headers := signedHeaders(req.Header.Get("Authorization")); slices.Contains(headers, "x-amz-content-sha256") {
				t.Errorf("SignedHeaders %v unexpectedly includes x-amz-content-sha256", headers)
			}
		})
	}
}
