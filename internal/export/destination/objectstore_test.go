package destination

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

func signedHeaders(auth string) []string {
	_, rest, found := strings.Cut(auth, "SignedHeaders=")
	if !found {
		return nil
	}
	list, _, _ := strings.Cut(rest, ",")
	return strings.Split(list, ";")
}

func TestObjectStoreSigningRegion(t *testing.T) {
	// AWS endpoint syntax, checked November 12, 2026: https://docs.aws.amazon.com/general/latest/gr/s3.html and https://docs.aws.amazon.com/AmazonS3/latest/userguide/VirtualHosting.html
	// Amazon S3 SigV4 header-based auth requires x-amz-content-sha256 on every request, checked December 29, 2026: https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-header-based-auth.html
	fixtureSum := sha256.Sum256([]byte("fixture"))
	fixtureDigest := hex.EncodeToString(fixtureSum[:])
	for _, tc := range []struct{ name, host, explicit, environment, want string }{
		{"regional", "bucket.s3.us-west-2.amazonaws.com", "", "fallback-region", "us-west-2"},
		{"dualstack", "bucket.s3.dualstack.us-west-2.amazonaws.com", "", "fallback-region", "us-west-2"},
		{"global", "bucket.s3.amazonaws.com", "", "fallback-region", "fallback-region"},
		{"override", "bucket.s3.dualstack.us-west-2.amazonaws.com", "explicit-region", "fallback-region", "explicit-region"},
		{"fips dualstack", "bucket.s3-fips.dualstack.us-west-2.amazonaws.com", "", "fallback-region", "us-west-2"},
		{"path style", "s3.us-west-2.amazonaws.com", "", "fallback-region", "us-west-2"},
		{"legacy", "bucket.s3-us-west-2.amazonaws.com", "", "fallback-region", "us-west-2"},
		{"custom", "bucket.s3.example.test", "", "fallback-region", "fallback-region"},
		{"accelerate", "bucket.s3-accelerate.amazonaws.com", "", "fallback-region", "fallback-region"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := LoadStore(FOCUS{Provider: "s3"}, "https://"+tc.host, []byte(`{"auth_mode":"static","region":"`+tc.explicit+`","secret":{"access_key_id":"fixture-access-key","secret_access_key":"fixture-secret-key"}}`))
			if err != nil {
				t.Fatal(err)
			}
			sender := NewSender(&egress.Policy{}, func(name string) string {
				if name == "AWS_REGION" {
					return tc.environment
				}
				return ""
			}, "installation")
			endpoint, _ := url.Parse("https://" + tc.host)
			req := httptest.NewRequest("PUT", endpoint.String()+"/part.jsonl", strings.NewReader("fixture"))
			if err := sender.authorize(t.Context(), req, store, endpoint, []byte("fixture")); err != nil {
				t.Fatal(err)
			}
			auth := req.Header.Get("Authorization")
			_, scope, found := strings.Cut(auth, "Credential=")
			fields := strings.Split(strings.Split(scope, ",")[0], "/")
			if !found || len(fields) < 5 {
				t.Fatal("signature has no credential scope")
			}
			if fields[2] != tc.want {
				t.Errorf("signed region %q, want %q", fields[2], tc.want)
			}
			if got := req.Header.Get("X-Amz-Content-Sha256"); got != fixtureDigest {
				t.Errorf("X-Amz-Content-Sha256 = %q, want %q", got, fixtureDigest)
			}
			if headers := signedHeaders(auth); !slices.Contains(headers, "x-amz-content-sha256") {
				t.Errorf("SignedHeaders %v does not include x-amz-content-sha256", headers)
			}
		})
	}
}

func TestObjectStoreS3ContentSHA256(t *testing.T) {
	// Amazon S3 SigV4 header-based auth requires x-amz-content-sha256 on every request, checked December 29, 2026: https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-header-based-auth.html
	store, err := LoadStore(FOCUS{Provider: "s3"}, "https://bucket.s3.us-west-2.amazonaws.com", []byte(`{"auth_mode":"static","region":"us-west-2","secret":{"access_key_id":"fixture-access-key","secret_access_key":"fixture-secret-key"}}`))
	if err != nil {
		t.Fatal(err)
	}
	sender := NewSender(&egress.Policy{}, func(string) string { return "" }, "installation")
	endpoint, _ := url.Parse("https://bucket.s3.us-west-2.amazonaws.com")

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"non-empty body", []byte(`{"event":"usage"}` + "\n")},
		{"empty slice body", []byte{}},
		{"nil body", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("PUT", endpoint.String()+"/part.jsonl", strings.NewReader(string(tc.body)))
			if err := sender.authorize(t.Context(), req, store, endpoint, tc.body); err != nil {
				t.Fatal(err)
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
}
