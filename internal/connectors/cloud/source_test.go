package cloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

func TestStoredCredentialsAreStrict(t *testing.T) {
	t.Parallel()
	source := NewSource(Dependencies{AzureCredential: entraCredentials(roundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid credential reached transport")
		return nil, ErrUnavailable
	}))})
	const fields = `"access_key_id":"abcdefghijklmnop","secret_access_key":"ABCDEFGHIJKLMNOP"`
	got, err := source.AWSCredentials(t.Context(), Key{}, Stored([]byte("{"+fields+`,"session_token":"session"}`)), "")
	if err != nil || got.AccessKeyID != "abcdefghijklmnop" || got.SecretAccessKey != "ABCDEFGHIJKLMNOP" || got.SessionToken != "session" {
		t.Fatal("static credentials lost fields", err)
	}
	for _, raw := range []string{"{}", "{" + fields + `,"unknown":1}`, "{" + fields + `,"session_token":"a b"}`, "{" + fields + "}" + strings.Repeat(" ", storedLimit)} {
		if _, err := source.AWSCredentials(t.Context(), Key{}, Stored([]byte(raw)), ""); !errors.Is(err, ErrRejected) {
			t.Errorf("AWS error %v", err)
		}
	}
	for _, raw := range []string{"{}", `{"tenant_id":"t","client_id":"c","client_secret":"a\nb"}`} {
		if _, err := source.AzureToken(t.Context(), Key{}, Stored([]byte(raw)), "scope"); !errors.Is(err, ErrRejected) {
			t.Errorf("Azure error %v", err)
		}
	}
}

type tokenFunc func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error)

func (f tokenFunc) GetToken(ctx context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return f(ctx, o)
}

func TestAzureExchangeFailures(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]error{400: ErrRejected, 403: ErrRejected, 408: ErrUnavailable, 429: ErrUnavailable, 503: ErrUnavailable} {
		source := NewSource(Dependencies{AzureCredential: func(Credential) (azcore.TokenCredential, error) {
			return tokenFunc(func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
				return azcore.AccessToken{}, fmt.Errorf("exchange: %w", &azidentity.AuthenticationFailedError{RawResponse: &http.Response{StatusCode: status}})
			}), nil
		}})
		if token, err := source.AzureToken(t.Context(), Key{}, Ambient(), "scope"); token != "" || !errors.Is(err, want) {
			t.Errorf("%d got %q %v", status, token, err)
		}
	}
}

func TestGoogleAmbientExchangeUsesInjectedFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(`{"type":"authorized_user","client_id":"fixture","client_secret":"example","refresh_token":"refresh"}`), 0600); err != nil {
		t.Fatal(err)
	}
	source := NewSource(Dependencies{Getenv: func(name string) string {
		if name != "GOOGLE_APPLICATION_CREDENTIALS" {
			t.Errorf("unexpected variable %s", name)
		}
		return path
	}, Public: roundTrip(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("refresh_token") != "refresh" {
			t.Error("missing refresh token")
		}
		response := reply(200, `{"access_token":"issued","token_type":"Bearer","expires_in":3600}`)
		response.Header.Set("Content-Type", "application/json")
		return response, nil
	})})
	if token, err := source.GoogleToken(t.Context(), Key{}, Ambient()); err != nil || token != "issued" {
		t.Fatalf("exchange %q %v", token, err)
	}
	if token, err := source.GoogleToken(t.Context(), Key{}, Stored([]byte("bad"))); err != nil || token != "issued" {
		t.Fatalf("cached %q %v", token, err)
	}
	if _, err := source.GoogleToken(t.Context(), Key{1}, Stored([]byte("bad"))); !errors.Is(err, ErrRejected) {
		t.Fatalf("distinct key %v", err)
	}
}

func TestGoogleDetectionFailureIsShared(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "missing.json")
	lookups := 0
	source := NewSource(Dependencies{Getenv: func(string) string { lookups++; return path }})
	for i := range 2 {
		if _, err := source.GoogleToken(t.Context(), Key{byte(i)}, Ambient()); !errors.Is(err, ErrRejected) {
			t.Fatalf("missing credentials %v", err)
		}
	}
	if lookups != 1 {
		t.Fatalf("repeated discovery after failure, lookups %d", lookups)
	}
}

func TestIBMExchangeAndRefresh(t *testing.T) {
	t.Parallel()
	const key = "fixture+key&value=1"
	calls := 0
	source := NewSource(Dependencies{IAMEndpoint: "https://example.invalid/token", Public: roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/token" || r.URL.RawQuery != "" || r.ParseForm() != nil || r.PostForm.Get("apikey") != key || r.PostForm.Get("grant_type") == "" {
			t.Fatal("wrong token request")
		}
		if calls == 1 {
			return reply(200, `{"access_token":"stale","expires_in":3600,"expiration":1}`), nil
		}
		return reply(200, fmt.Sprintf(`{"access_token":"token%d","expires_in":3600}`, calls)), nil
	})})
	if _, err := source.IBMToken(t.Context(), Key{}, []byte("short")); !errors.Is(err, ErrRejected) || calls != 0 {
		t.Fatal("invalid key reached transport")
	}
	for _, tc := range []struct {
		k    Key
		want string
	}{{Key{}, "stale"}, {Key{}, "token2"}, {Key{}, "token2"}, {Key{1}, "token3"}} {
		got, err := source.IBMToken(t.Context(), tc.k, []byte(key))
		if err != nil || got != tc.want {
			t.Fatalf("got %q %v want %q", got, err, tc.want)
		}
	}
}
