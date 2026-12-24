package store

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cloudauth "cloud.google.com/go/auth"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

const (
	vaultJWT   = "workload.jwt.value"
	vaultToken = "s.client-token"
	vaultRole  = "olp"
	liveSecret = `{"data":{"data":{"api_key":"sk-pinned","count":3},"metadata":{"version":REQUESTED,"destroyed":false,"deletion_time":""}}}`
)

type answers struct {
	status int
	secret string
	plain  string
}

type vault struct {
	server   *httptest.Server
	logins   atomic.Int32
	requests atomic.Int32
}

func newVault(t *testing.T, a answers) *vault {
	t.Helper()
	v := &vault{}
	authorized := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Vault-Token") == vaultToken {
			return true
		}
		http.Error(w, "permission denied for "+vaultJWT, http.StatusForbidden)
		return false
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/auth/kubernetes/prod/login", func(w http.ResponseWriter, r *http.Request) {
		v.logins.Add(1)
		var login struct{ Role, JWT string }
		if json.NewDecoder(r.Body).Decode(&login) != nil || login.Role != vaultRole || login.JWT != vaultJWT {
			http.Error(w, "permission denied for "+vaultJWT, http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"auth":{"client_token":"` + vaultToken + `"}}`))
	})
	mux.HandleFunc("GET /v1/secret/data/provider", func(w http.ResponseWriter, r *http.Request) {
		if authorized(w, r) {
			w.WriteHeader(cmp.Or(a.status, http.StatusOK))
			_, _ = w.Write([]byte(strings.ReplaceAll(a.secret, "REQUESTED", r.URL.Query().Get("version"))))
		}
	})
	mux.HandleFunc("POST /v1/transit/decrypt/master", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Ciphertext string }
		if authorized(w, r) && json.NewDecoder(r.Body).Decode(&body) == nil && body.Ciphertext == "vault:v1:sealed" {
			_, _ = w.Write([]byte(`{"data":{"plaintext":"` + a.plain + `"}}`))
		}
	})
	v.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.requests.Add(1)
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(v.server.Close)
	return v
}

func (v *vault) reference(field string) Reference {
	return Reference{Store: "vault", SecretID: v.server.URL + "/v1/secret/data/provider", Version: "3", Field: field}
}

func jwtFile(t *testing.T, jwt string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jwt")
	if err := os.WriteFile(path, []byte(jwt+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func resolver(origin, jwt string) *Resolver {
	policy := egress.Policy{Strict: true, AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	environment := map[string]string{"OLP_VAULT_ADDR": origin, "OLP_VAULT_AUTH_MOUNT": "kubernetes/prod", "OLP_VAULT_ROLE": vaultRole, "OLP_VAULT_JWT_FILE": jwt}
	return New(policy, func(name string) string { return environment[name] })
}

func TestVaultPlainHTTPRequiresHostException(t *testing.T) {
	t.Parallel()
	v := newVault(t, answers{secret: liveSecret})
	environment := map[string]string{
		"OLP_VAULT_ADDR":     v.server.URL,
		"OLP_VAULT_ROLE":     vaultRole,
		"OLP_VAULT_JWT_FILE": jwtFile(t, vaultJWT, 0600),
	}
	policy := egress.Policy{Strict: true, AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	r := New(policy, func(name string) string { return environment[name] })
	if _, err := r.Resolve(t.Context(), v.reference("api_key")); !errors.Is(err, ErrUnavailable) || v.requests.Load() != 0 {
		t.Fatalf("unlisted plain HTTP Vault returned %v after %d requests", err, v.requests.Load())
	}
}

func TestVaultRefusalsCarryNoServiceResponse(t *testing.T) {
	v := newVault(t, answers{secret: liveSecret})
	_, err := resolver(v.server.URL, jwtFile(t, "another.jwt", 0600)).Resolve(t.Context(), v.reference("api_key"))
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), vaultJWT) || !strings.Contains(err.Error(), "403") || v.logins.Load() != 1 {
		t.Errorf("got %v after %d logins, want a redacted HTTP 403 wrapping %v", err, v.logins.Load(), ErrUnavailable)
	}
}

func TestUnwrapAcceptsOnlyA256BitKey(t *testing.T) {
	unwrap := func(size int) ([]byte, error) {
		v := newVault(t, answers{plain: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", size)))})
		key := WrappedKey{Store: "vault", KeyID: v.server.URL + "/v1/transit/keys/master", Ciphertext: "vault:v1:sealed"}
		return resolver(v.server.URL, jwtFile(t, vaultJWT, 0400)).Unwrap(t.Context(), key)
	}
	if plain, err := unwrap(32); err != nil || string(plain) != strings.Repeat("k", 32) {
		t.Fatalf("got %d bytes, %v", len(plain), err)
	}
	for _, size := range []int{0, 16, 31, 33, 64} {
		if plain, err := unwrap(size); !errors.Is(err, ErrUnavailable) {
			t.Errorf("a %d byte key: got %d bytes, %v", size, len(plain), err)
		}
	}
}

func TestAzureRejectsNonVaultHosts(t *testing.T) {
	version := strings.Repeat("a", 32)
	for _, valid := range []string{
		"https://my-vault.vault.azure.net/secrets/api-key",
		"https://MyVault01.vault.usgovcloudapi.net/secrets/api-key",
		"https://vault123.vault.azure.cn/secrets/api-key",
	} {
		ref := Reference{Store: "azure", SecretID: valid, Version: version}
		if err := ref.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{
		"https://attacker.example/secrets/api-key",
		"https://a.b.vault.azure.net/secrets/api-key",
		"https://my-vault.vault.azure.net:8443/secrets/api-key",
		"https://127.0.0.1/secrets/api-key",
		"https://my-vault.vault.azure.net./secrets/api-key",
		"https://vault.azure.net/secrets/api-key",
	} {
		ref := Reference{Store: "azure", SecretID: invalid}
		if err := ref.Validate(); err == nil {
			t.Errorf("Validate(%q) succeeded, want error", invalid)
		}
		if _, err := New(egress.Policy{Strict: true}, func(string) string { return "" }).Resolve(t.Context(), ref); err == nil {
			t.Errorf("Resolve(%q) succeeded, want error", invalid)
		}
		key := WrappedKey{Store: "azure", KeyID: strings.Replace(invalid, "/secrets/", "/keys/", 1) + "/" + version, Ciphertext: "abcd"}
		if err := key.Validate(); err == nil {
			t.Errorf("WrappedKey.Validate(%q) succeeded, want error", key.KeyID)
		}
	}
}

type staticGoogleToken string

func (t staticGoogleToken) Token(context.Context) (*cloudauth.Token, error) {
	return &cloudauth.Token{Value: string(t)}, nil
}

type staticAzureCredential string

func (c staticAzureCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: string(c), ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestAWSConfigDoesNotBlockOtherProvidersOrRegions(t *testing.T) {
	t.Parallel()
	r := New(egress.Policy{Strict: true}, func(string) string { return "" })

	// Pre-populate GCP and Azure credential state so token lookups only acquire r.mu and return.
	r.google = make(chan credentialResult, 1)
	r.google <- credentialResult{credential: cloudauth.NewCredentials(&cloudauth.CredentialsOptions{
		TokenProvider: staticGoogleToken("gcp-token"),
	})}
	r.azure = staticAzureCredential("azure-token")

	blockedStarted := make(chan struct{})
	releaseBlocked := make(chan struct{})
	var calls atomic.Int32
	r.loadAWS = func(_ context.Context, region string) (aws.Config, error) {
		calls.Add(1)
		if region == "eu-west-1" {
			close(blockedStarted)
			<-releaseBlocked
		}
		return aws.Config{Region: region}, nil
	}

	// Prime cache with us-east-1.
	cfg, err := r.awsConfig(t.Context(), "us-east-1")
	if err != nil || cfg.Region != "us-east-1" {
		t.Fatalf("priming us-east-1: got (%q, %v)", cfg.Region, err)
	}

	// Start an in-flight load for eu-west-1.
	blockedDone := make(chan error, 1)
	go func() {
		loaded, loadErr := r.awsConfig(t.Context(), "eu-west-1")
		if loadErr != nil {
			blockedDone <- loadErr
			return
		}
		if loaded.Region != "eu-west-1" {
			blockedDone <- fmt.Errorf("got region %q, want eu-west-1", loaded.Region)
			return
		}
		blockedDone <- nil
	}()
	<-blockedStarted

	// Cached AWS hit must not block and must not invoke loadAWS again.
	callsBeforeHit := calls.Load()
	if hit, err := r.awsConfig(t.Context(), "us-east-1"); err != nil || hit.Region != "us-east-1" {
		t.Fatalf("cached awsConfig hit while blocked: got (%q, %v)", hit.Region, err)
	}
	if calls.Load() != callsBeforeHit {
		t.Fatalf("cached hit invoked loadAWS: got %d calls, want %d", calls.Load(), callsBeforeHit)
	}

	// Uncached lookup for a different AWS region must not block.
	if other, err := r.awsConfig(t.Context(), "ap-southeast-1"); err != nil || other.Region != "ap-southeast-1" {
		t.Fatalf("other region awsConfig while blocked: got (%q, %v)", other.Region, err)
	}

	// GCP and Azure paths (which acquire r.mu) must not block.
	if tok, err := r.googleToken(t.Context()); err != nil || tok != "gcp-token" {
		t.Fatalf("googleToken while AWS load blocked: got (%q, %v)", tok, err)
	}
	if tok, err := r.azureToken(t.Context(), "my-vault.vault.azure.net"); err != nil || tok != "azure-token" {
		t.Fatalf("azureToken while AWS load blocked: got (%q, %v)", tok, err)
	}

	close(releaseBlocked)
	if err := <-blockedDone; err != nil {
		t.Fatalf("blocked eu-west-1 load failed: %v", err)
	}
}

func TestAWSConfigSingleflightDeduplicatesSameRegion(t *testing.T) {
	t.Parallel()
	r := New(egress.Policy{Strict: true}, func(string) string { return "" })

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	r.loadAWS = func(_ context.Context, region string) (aws.Config, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return aws.Config{Region: region}, nil
	}

	const waiters = 8
	errs := make(chan error, waiters)
	var wg sync.WaitGroup
	for range waiters {
		wg.Go(func() {
			cfg, err := r.awsConfig(t.Context(), "us-west-2")
			if err != nil {
				errs <- err
				return
			}
			if cfg.Region != "us-west-2" {
				errs <- fmt.Errorf("got region %q, want us-west-2", cfg.Region)
			}
		})
	}

	<-started
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Errorf("concurrent awsConfig failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loadAWS called %d times for %d concurrent waiters, want 1", got, waiters)
	}
}

func TestAWSConfigCallerCancellationIsIsolated(t *testing.T) {
	t.Parallel()
	r := New(egress.Policy{Strict: true}, func(string) string { return "" })

	started := make(chan struct{})
	release := make(chan struct{})
	var loadCtxErr atomic.Pointer[error]
	var calls atomic.Int32
	r.loadAWS = func(loadCtx context.Context, region string) (aws.Config, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		if err := loadCtx.Err(); err != nil {
			loadCtxErr.Store(&err)
			return aws.Config{}, err
		}
		return aws.Config{Region: region}, nil
	}

	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()

	errCh1 := make(chan error, 1)
	go func() {
		_, err := r.awsConfig(ctx1, "ca-central-1")
		errCh1 <- err
	}()
	<-started

	errCh2 := make(chan error, 1)
	go func() {
		cfg, err := r.awsConfig(t.Context(), "ca-central-1")
		if err != nil {
			errCh2 <- err
			return
		}
		if cfg.Region != "ca-central-1" {
			errCh2 <- fmt.Errorf("got region %q, want ca-central-1", cfg.Region)
			return
		}
		errCh2 <- nil
	}()
	time.Sleep(10 * time.Millisecond)

	// Cancel caller 1 while load is still in flight.
	cancel1()
	if err := <-errCh1; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled caller got %v, want %v", err, ErrUnavailable)
	}

	// Release load and verify caller 2 succeeds and the detached context was not cancelled.
	close(release)
	if err := <-errCh2; err != nil {
		t.Fatalf("sibling waiter failed after caller 1 cancelled: %v", err)
	}
	if ptr := loadCtxErr.Load(); ptr != nil {
		t.Fatalf("detached load context was cancelled: %v", *ptr)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loadAWS called %d times, want 1", got)
	}
}

func TestAWSConfigDoesNotCacheErrors(t *testing.T) {
	t.Parallel()
	r := New(egress.Policy{Strict: true}, func(string) string { return "" })

	var calls atomic.Int32
	r.loadAWS = func(_ context.Context, region string) (aws.Config, error) {
		if calls.Add(1) == 1 {
			return aws.Config{}, errors.New("transient IMDS failure")
		}
		return aws.Config{Region: region}, nil
	}

	if _, err := r.awsConfig(t.Context(), "sa-east-1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("first call got %v, want %v", err, ErrUnavailable)
	}
	if cfg, err := r.awsConfig(t.Context(), "sa-east-1"); err != nil || cfg.Region != "sa-east-1" {
		t.Fatalf("retry call got (%q, %v), want (sa-east-1, nil)", cfg.Region, err)
	}
	if cfg, err := r.awsConfig(t.Context(), "sa-east-1"); err != nil || cfg.Region != "sa-east-1" {
		t.Fatalf("cached call got (%q, %v), want (sa-east-1, nil)", cfg.Region, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("loadAWS called %d times, want 2", got)
	}
}

func TestAWSConfigLRUEviction(t *testing.T) {
	t.Parallel()
	r := New(egress.Policy{Strict: true}, func(string) string { return "" })

	var calls atomic.Int32
	r.loadAWS = func(_ context.Context, region string) (aws.Config, error) {
		calls.Add(1)
		return aws.Config{Region: region}, nil
	}

	// Fill cache to capacity (16 regions: region-00 .. region-15).
	for i := range maxAWSConfigs {
		region := fmt.Sprintf("region-%02d", i)
		if _, err := r.awsConfig(t.Context(), region); err != nil {
			t.Fatalf("load %s: %v", region, err)
		}
	}
	if got := calls.Load(); got != maxAWSConfigs {
		t.Fatalf("after filling cache: got %d calls, want %d", got, maxAWSConfigs)
	}

	// Touch region-00 so region-01 becomes least-recently-used.
	if _, err := r.awsConfig(t.Context(), "region-00"); err != nil {
		t.Fatalf("touch region-00: %v", err)
	}
	if got := calls.Load(); got != maxAWSConfigs {
		t.Fatalf("touching cached region-00 triggered load: got %d calls, want %d", got, maxAWSConfigs)
	}

	// Insert 17th region; only region-01 should be evicted.
	if _, err := r.awsConfig(t.Context(), "region-16"); err != nil {
		t.Fatalf("load region-16: %v", err)
	}
	if got := calls.Load(); got != maxAWSConfigs+1 {
		t.Fatalf("after 17th region: got %d calls, want %d", got, maxAWSConfigs+1)
	}

	// All other regions (region-00 and region-02..region-16) must remain cached.
	for i := range maxAWSConfigs + 1 {
		if i == 1 {
			continue
		}
		region := fmt.Sprintf("region-%02d", i)
		if _, err := r.awsConfig(t.Context(), region); err != nil {
			t.Fatalf("cached lookup %s: %v", region, err)
		}
	}
	if got := calls.Load(); got != maxAWSConfigs+1 {
		t.Fatalf("expected only single-entry eviction, but cached lookups triggered loads: got %d calls, want %d", got, maxAWSConfigs+1)
	}

	// Requesting evicted region-01 must trigger a fresh load.
	if _, err := r.awsConfig(t.Context(), "region-01"); err != nil {
		t.Fatalf("reload region-01: %v", err)
	}
	if got := calls.Load(); got != maxAWSConfigs+2 {
		t.Fatalf("reloading evicted region-01: got %d calls, want %d", got, maxAWSConfigs+2)
	}
}

func BenchmarkResolverAWSConfigParallel8(b *testing.B) {
	const parallelism = 8
	r := New(egress.Policy{Strict: true}, func(string) string { return "" })
	r.loadAWS = func(_ context.Context, region string) (aws.Config, error) {
		if strings.HasPrefix(region, "miss-") {
			time.Sleep(500 * time.Microsecond)
		}
		return aws.Config{Region: region}, nil
	}

	cachedRegions := []string{"us-east-1", "us-west-2", "eu-west-1", "ap-southeast-1"}
	for _, region := range cachedRegions {
		if _, err := r.awsConfig(b.Context(), region); err != nil {
			b.Fatal(err)
		}
	}

	b.ResetTimer()
	var ops atomic.Int64
	var missSeq atomic.Int64
	errCh := make(chan error, parallelism)
	var wg sync.WaitGroup
	for worker := range parallelism {
		wg.Go(func() {
			for {
				n := ops.Add(1)
				if n > int64(b.N) {
					return
				}
				region := cachedRegions[int(n)%len(cachedRegions)]
				if worker == 0 && n%512 == 0 {
					region = fmt.Sprintf("miss-%d", missSeq.Add(1))
				}
				if _, err := r.awsConfig(b.Context(), region); err != nil {
					errCh <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		b.Fatal(err)
	}
}
