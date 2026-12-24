package cloud

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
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

func makeKey(n int) Key {
	var k Key
	k[0] = byte(n)
	k[1] = byte(n >> 8)
	return k
}

func TestCacheLRUEvictionAndInPlaceUpdate(t *testing.T) {
	t.Parallel()
	var c cache[int]
	for i := range cacheLimit {
		c.put(makeKey(i), i)
	}
	if len(c.entries) != cacheLimit {
		t.Fatalf("len=%d want %d", len(c.entries), cacheLimit)
	}
	// Access key 0 so it becomes most recently used and key 1 becomes least recently used.
	if got, ok := c.get(makeKey(0)); !ok || got != 0 {
		t.Fatalf("get(0)=%d,%v want 0,true", got, ok)
	}
	// Inserting key 256 must evict only key 1.
	c.put(makeKey(cacheLimit), cacheLimit)
	if len(c.entries) != cacheLimit {
		t.Fatalf("after insert len=%d want %d", len(c.entries), cacheLimit)
	}
	if _, ok := c.get(makeKey(1)); ok {
		t.Fatal("expected least recently used key 1 to be evicted")
	}
	if got, ok := c.get(makeKey(0)); !ok || got != 0 {
		t.Fatalf("expected recently accessed key 0 to remain, got %d,%v", got, ok)
	}
	for i := 2; i <= cacheLimit; i++ {
		if got, ok := c.get(makeKey(i)); !ok || got != i {
			t.Fatalf("key %d missing after single eviction: got %d,%v", i, got, ok)
		}
	}
	// Updating an existing key at cacheLimit must keep all other 255 entries intact.
	c.put(makeKey(2), 2002)
	if len(c.entries) != cacheLimit {
		t.Fatalf("after in-place update len=%d want %d", len(c.entries), cacheLimit)
	}
	if got, ok := c.get(makeKey(2)); !ok || got != 2002 {
		t.Fatalf("updated key 2 got %d,%v want 2002,true", got, ok)
	}
	if got, ok := c.get(makeKey(0)); !ok || got != 0 {
		t.Fatalf("key 0 evicted on in-place update: got %d,%v", got, ok)
	}
	for i := 3; i <= cacheLimit; i++ {
		if got, ok := c.get(makeKey(i)); !ok || got != i {
			t.Fatalf("key %d evicted on in-place update: got %d,%v", i, got, ok)
		}
	}
}

func testServiceAccountJSON(t *testing.T) []byte {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})
	raw, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "test-project",
		"private_key":  string(keyPEM),
		"client_email": "svc@test-project.iam.gserviceaccount.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func runConcurrent(callers int, fn func(int) (string, error)) ([]string, []error) {
	results := make([]string, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = fn(idx)
		}(i)
	}
	close(start)
	wg.Wait()
	return results, errs
}

func TestGoogleTokenCoalescesConcurrentRefreshesAndCachesCredentials(t *testing.T) {
	t.Parallel()
	const callers = 50
	saJSON := testServiceAccountJSON(t)

	var exchanges atomic.Int32
	var expirySeconds atomic.Int32
	expirySeconds.Store(3600)
	gate := make(chan struct{})
	var gateOnce sync.Once
	started := make(chan struct{}, 1)

	source := NewSource(Dependencies{
		Public: roundTrip(func(*http.Request) (*http.Response, error) {
			n := exchanges.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-gate
			resp := reply(200, fmt.Sprintf(`{"access_token":"google-%d","token_type":"Bearer","expires_in":%d}`, n, expirySeconds.Load()))
			resp.Header.Set("Content-Type", "application/json")
			return resp, nil
		}),
	})

	// Cold miss with 50 concurrent callers on stored service account.
	keyCold := Key{10}
	go func() {
		<-started
		gateOnce.Do(func() { close(gate) })
	}()
	tokens, errs := runConcurrent(callers, func(int) (string, error) {
		return source.GoogleToken(t.Context(), keyCold, Stored(saJSON))
	})
	if got := exchanges.Load(); got != 1 {
		t.Fatalf("cold miss exchanges=%d want 1", got)
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != "google-1" {
			t.Fatalf("caller %d got %q %v want google-1 nil", i, tokens[i], errs[i])
		}
	}

	// Expiry window refresh with 50 concurrent callers reuses cached *cloudauth.Credentials.
	keyRefresh := Key{11}
	expirySeconds.Store(10) // Within earlyRefresh (30s) window so subsequent calls trigger refresh.
	first, err := source.GoogleToken(t.Context(), keyRefresh, Stored(saJSON))
	if err != nil || first != "google-2" {
		t.Fatalf("initial expiring token got %q %v", first, err)
	}
	credsBefore, ok := source.googleCreds.get(keyRefresh)
	if !ok || credsBefore == nil {
		t.Fatal("expected stored Google credentials to be cached")
	}

	expirySeconds.Store(3600)
	tokens, errs = runConcurrent(callers, func(int) (string, error) {
		return source.GoogleToken(t.Context(), keyRefresh, Stored(saJSON))
	})
	if got := exchanges.Load(); got != 3 {
		t.Fatalf("expiry refresh total exchanges=%d want 3", got)
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != "google-3" {
			t.Fatalf("refresh caller %d got %q %v want google-3 nil", i, tokens[i], errs[i])
		}
	}
	credsAfter, ok := source.googleCreds.get(keyRefresh)
	if !ok || credsAfter != credsBefore {
		t.Fatal("expected stored Google credentials instance to be reused across refreshes")
	}
}

func TestAzureTokenCoalescesConcurrentRefreshesAndCredentials(t *testing.T) {
	t.Parallel()
	const callers = 50
	var credCalls atomic.Int32
	var tokenCalls atomic.Int32

	source := NewSource(Dependencies{
		AzureCredential: func(Credential) (azcore.TokenCredential, error) {
			credCalls.Add(1)
			return tokenFunc(func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
				n := tokenCalls.Add(1)
				return azcore.AccessToken{
					Token:     fmt.Sprintf("azure-%d", n),
					ExpiresOn: time.Now().Add(time.Hour),
				}, nil
			}), nil
		},
	})

	key := Key{20}
	// Cold miss: 50 concurrent callers construct 1 credential and perform 1 token exchange.
	tokens, errs := runConcurrent(callers, func(int) (string, error) {
		return source.AzureToken(t.Context(), key, Ambient(), "https://cognitiveservices.azure.com/.default")
	})
	if credCalls.Load() != 1 || tokenCalls.Load() != 1 {
		t.Fatalf("cold miss credCalls=%d tokenCalls=%d want 1,1", credCalls.Load(), tokenCalls.Load())
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != "azure-1" {
			t.Fatalf("caller %d got %q %v want azure-1 nil", i, tokens[i], errs[i])
		}
	}

	// Expiry window: 50 concurrent callers reuse credential and perform 1 refresh.
	source.azureTokens.put(key, azcore.AccessToken{Token: "expiring", ExpiresOn: time.Now().Add(earlyRefresh / 2)})
	tokens, errs = runConcurrent(callers, func(int) (string, error) {
		return source.AzureToken(t.Context(), key, Ambient(), "https://cognitiveservices.azure.com/.default")
	})
	if credCalls.Load() != 1 || tokenCalls.Load() != 2 {
		t.Fatalf("expiry refresh credCalls=%d tokenCalls=%d want 1,2", credCalls.Load(), tokenCalls.Load())
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != "azure-2" {
			t.Fatalf("refresh caller %d got %q %v want azure-2 nil", i, tokens[i], errs[i])
		}
	}
}

func TestIBMTokenCoalescesConcurrentRefreshes(t *testing.T) {
	t.Parallel()
	const callers = 50
	const apiKey = "fixture-concurrent-ibm-apikey"
	var calls atomic.Int32

	source := NewSource(Dependencies{
		IAMEndpoint: "https://example.invalid/token",
		Public: roundTrip(func(*http.Request) (*http.Response, error) {
			n := calls.Add(1)
			return reply(200, fmt.Sprintf(`{"access_token":"ibm-%d","expires_in":3600}`, n)), nil
		}),
	})

	key := Key{30}
	tokens, errs := runConcurrent(callers, func(int) (string, error) {
		return source.IBMToken(t.Context(), key, []byte(apiKey))
	})
	if calls.Load() != 1 {
		t.Fatalf("cold miss calls=%d want 1", calls.Load())
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != "ibm-1" {
			t.Fatalf("caller %d got %q %v want ibm-1 nil", i, tokens[i], errs[i])
		}
	}

	// Expiry window: force refresh threshold into the past.
	source.ibmTokens.put(key, ibmToken{value: "expiring", refresh: time.Now().Add(-time.Second)})
	tokens, errs = runConcurrent(callers, func(int) (string, error) {
		return source.IBMToken(t.Context(), key, []byte(apiKey))
	})
	if calls.Load() != 2 {
		t.Fatalf("expiry refresh calls=%d want 2", calls.Load())
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != "ibm-2" {
			t.Fatalf("refresh caller %d got %q %v want ibm-2 nil", i, tokens[i], errs[i])
		}
	}
}

type awsProviderFunc func(context.Context) (aws.Credentials, error)

func (f awsProviderFunc) Retrieve(ctx context.Context) (aws.Credentials, error) {
	return f(ctx)
}

func TestChainedAWSCredentialsCoalescesConcurrentLoads(t *testing.T) {
	t.Parallel()
	const callers = 50
	var loads atomic.Int32
	var retrieves atomic.Int32

	source := NewSource(Dependencies{})
	key := Key{40}
	customOption := func(o *awsconfig.LoadOptions) error {
		loads.Add(1)
		o.SharedConfigFiles = []string{}
		o.SharedCredentialsFiles = []string{}
		o.Credentials = aws.NewCredentialsCache(awsProviderFunc(func(context.Context) (aws.Credentials, error) {
			n := retrieves.Add(1)
			return aws.Credentials{
				AccessKeyID:     fmt.Sprintf("AKIA-TEST-%d", n),
				SecretAccessKey: "SECRET-KEY-TEST",
				CanExpire:       true,
				Expires:         time.Now().Add(time.Hour),
			}, nil
		}))
		return nil
	}

	results, errs := runConcurrent(callers, func(int) (string, error) {
		creds, err := source.chainedAWSCredentials(t.Context(), key, "us-east-1", customOption)
		return creds.AccessKeyID, err
	})
	if loads.Load() != 1 || retrieves.Load() != 1 {
		t.Fatalf("loads=%d retrieves=%d want 1,1", loads.Load(), retrieves.Load())
	}
	for i := range callers {
		if errs[i] != nil || results[i] != "AKIA-TEST-1" {
			t.Fatalf("caller %d got %q %v want AKIA-TEST-1 nil", i, results[i], errs[i])
		}
	}
}

func TestCancelledCallerDoesNotAbortSharedRefresh(t *testing.T) {
	t.Parallel()

	t.Run("ibm", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32

		source := NewSource(Dependencies{
			IAMEndpoint: "https://example.invalid/token",
			Public: roundTrip(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				close(started)
				select {
				case <-release:
					return reply(200, `{"access_token":"ibm-shared","expires_in":3600}`), nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}),
		})

		key := Key{50}
		const apiKey = "fixture-cancel-isolation-key"
		ctx1, cancel1 := context.WithCancel(t.Context())
		err1Ch := make(chan error, 1)
		go func() {
			_, err := source.IBMToken(ctx1, key, []byte(apiKey))
			err1Ch <- err
		}()
		<-started

		type result struct {
			token string
			err   error
		}
		res2Ch := make(chan result, 1)
		go func() {
			tok, err := source.IBMToken(t.Context(), key, []byte(apiKey))
			res2Ch <- result{tok, err}
		}()

		cancel1()
		if err := <-err1Ch; !errors.Is(err, ErrUnavailable) {
			t.Fatalf("cancelled caller got %v want ErrUnavailable", err)
		}
		close(release)
		res2 := <-res2Ch
		if res2.err != nil || res2.token != "ibm-shared" {
			t.Fatalf("surviving caller got %q %v want ibm-shared nil", res2.token, res2.err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d want 1", calls.Load())
		}
	})

	t.Run("azure", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32

		source := NewSource(Dependencies{
			AzureCredential: func(Credential) (azcore.TokenCredential, error) {
				return tokenFunc(func(ctx context.Context, _ policy.TokenRequestOptions) (azcore.AccessToken, error) {
					calls.Add(1)
					close(started)
					select {
					case <-release:
						return azcore.AccessToken{Token: "azure-shared", ExpiresOn: time.Now().Add(time.Hour)}, nil
					case <-ctx.Done():
						return azcore.AccessToken{}, ctx.Err()
					}
				}), nil
			},
		})

		key := Key{51}
		ctx1, cancel1 := context.WithCancel(t.Context())
		err1Ch := make(chan error, 1)
		go func() {
			_, err := source.AzureToken(ctx1, key, Ambient(), "scope")
			err1Ch <- err
		}()
		<-started

		type result struct {
			token string
			err   error
		}
		res2Ch := make(chan result, 1)
		go func() {
			tok, err := source.AzureToken(t.Context(), key, Ambient(), "scope")
			res2Ch <- result{tok, err}
		}()

		cancel1()
		if err := <-err1Ch; !errors.Is(err, ErrUnavailable) {
			t.Fatalf("cancelled caller got %v want ErrUnavailable", err)
		}
		close(release)
		res2 := <-res2Ch
		if res2.err != nil || res2.token != "azure-shared" {
			t.Fatalf("surviving caller got %q %v want azure-shared nil", res2.token, res2.err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d want 1", calls.Load())
		}
	})

	t.Run("google", func(t *testing.T) {
		t.Parallel()
		saJSON := testServiceAccountJSON(t)
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32

		source := NewSource(Dependencies{
			Public: roundTrip(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				close(started)
				select {
				case <-release:
					resp := reply(200, `{"access_token":"google-shared","token_type":"Bearer","expires_in":3600}`)
					resp.Header.Set("Content-Type", "application/json")
					return resp, nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}),
		})

		key := Key{52}
		ctx1, cancel1 := context.WithCancel(t.Context())
		err1Ch := make(chan error, 1)
		go func() {
			_, err := source.GoogleToken(ctx1, key, Stored(saJSON))
			err1Ch <- err
		}()
		<-started

		type result struct {
			token string
			err   error
		}
		res2Ch := make(chan result, 1)
		go func() {
			tok, err := source.GoogleToken(t.Context(), key, Stored(saJSON))
			res2Ch <- result{tok, err}
		}()

		cancel1()
		if err := <-err1Ch; !errors.Is(err, ErrUnavailable) {
			t.Fatalf("cancelled caller got %v want ErrUnavailable", err)
		}
		close(release)
		res2 := <-res2Ch
		if res2.err != nil || res2.token != "google-shared" {
			t.Fatalf("surviving caller got %q %v want google-shared nil", res2.token, res2.err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d want 1", calls.Load())
		}
	})
}

func TestInvalidInputsFailFastBeforeSingleflight(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	source := NewSource(Dependencies{
		IAMEndpoint: "https://example.invalid/token",
		Public: roundTrip(func(*http.Request) (*http.Response, error) {
			close(started)
			<-release
			return reply(200, `{"access_token":"ok","expires_in":3600}`), nil
		}),
		AzureCredential: entraCredentials(roundTrip(func(*http.Request) (*http.Response, error) {
			t.Fatal("invalid Azure credential reached transport")
			return nil, ErrUnavailable
		})),
	})

	key := Key{60}
	done := make(chan error, 1)
	go func() {
		_, err := source.IBMToken(t.Context(), key, []byte("valid-ibm-api-key-123456"))
		done <- err
	}()
	<-started

	// Invalid inputs must fail immediately with ErrRejected without waiting for the blocked flight.
	if _, err := source.IBMToken(t.Context(), key, []byte("short")); !errors.Is(err, ErrRejected) {
		t.Fatalf("invalid IBM key got %v want ErrRejected", err)
	}
	if _, err := source.AzureToken(t.Context(), key, Stored([]byte("{}")), "scope"); !errors.Is(err, ErrRejected) {
		t.Fatalf("invalid Azure stored credential got %v want ErrRejected", err)
	}
	if _, err := source.GoogleToken(t.Context(), key, Stored([]byte("not-json"))); !errors.Is(err, ErrRejected) {
		t.Fatalf("invalid Google stored credential got %v want ErrRejected", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("in-flight IBM exchange failed: %v", err)
	}
}

func BenchmarkConcurrentTokenRefresh(b *testing.B) {
	const apiKey = "benchmark-ibm-api-key-123456"
	var exchanges atomic.Int64
	source := NewSource(Dependencies{
		IAMEndpoint: "https://example.invalid/token",
		Public: roundTrip(func(*http.Request) (*http.Response, error) {
			exchanges.Add(1)
			return reply(200, `{"access_token":"bench-token","expires_in":3600}`), nil
		}),
	})
	key := Key{99}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			token, err := source.IBMToken(b.Context(), key, []byte(apiKey))
			if err != nil || token != "bench-token" {
				b.Fatalf("IBMToken got %q %v", token, err)
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(exchanges.Load()), "exchanges")
	if got := exchanges.Load(); got != 1 {
		b.Fatalf("expected O(1) upstream exchange, got %d", got)
	}
}
