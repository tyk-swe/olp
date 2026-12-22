package store

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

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
