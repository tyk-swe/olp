package cloud

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestIdentityRequestsReachOnlyTheEndpointsTheEnvironmentNames(t *testing.T) {
	t.Parallel()
	loopback := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(identity.Close)
	transports := map[string]struct {
		variable  string
		transport func(getenv func(string) string) http.RoundTripper
	}{
		"a Microsoft managed identity endpoint": {"IDENTITY_ENDPOINT", func(getenv func(string) string) http.RoundTripper {
			return azureIdentity(loopback, nil, getenv)
		}},
		"an AWS container credentials endpoint": {"AWS_CONTAINER_CREDENTIALS_FULL_URI", func(getenv func(string) string) http.RoundTripper {
			return Billing(loopback, bounded(&egress.Policy{Strict: true}), getenv).Metadata
		}},
	}
	for name, c := range transports {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			unnamed := func(string) string { return "" }
			if response, err := client(c.transport(unnamed)).Get(identity.URL); err == nil {
				_ = response.Body.Close()
				t.Fatal("an endpoint the environment does not name was reached")
			}
			named := func(variable string) string { return map[string]string{c.variable: identity.URL}[variable] }
			response, err := client(c.transport(named)).Get(identity.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				t.Fatalf("status %d from the named endpoint", response.StatusCode)
			}
		})
	}
}

func TestIdentityTransportRouting(t *testing.T) {
	t.Parallel()
	const identity = "http://127.0.0.1:9999"
	getenv := func(variable string) string {
		return map[string]string{"IDENTITY_ENDPOINT": identity, "AWS_CONTAINER_CREDENTIALS_FULL_URI": identity}[variable]
	}
	unnamed := func(string) string { return "" }
	metadata := roundTrip(func(*http.Request) (*http.Response, error) { return reply(204, ""), nil })
	public := roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, ""), nil })
	strict := &egress.Policy{Strict: true}
	for _, tc := range []struct {
		name, url string
		transport http.RoundTripper
		status    int
	}{
		{"azure local", identity, azureIdentityTransport{boundedTransport{metadata, azureIdentityPolicy(strict, getenv)}, public, getenv}, 204},
		{"azure unnamed", identity, azureIdentityTransport{metadata, public, unnamed}, 0},
		{"azure authority", "https://" + strings.ToUpper(azureAuthorityHosts[0]) + "./token", azureIdentityTransport{metadata, public, getenv}, 200},
		{"azure unrelated", "https://other.invalid", azureIdentityTransport{metadata, public, getenv}, 0},
		{"aws local", identity, awsIdentityTransport{metadata, public, getenv}, 204},
		{"aws unnamed", identity, awsIdentityTransport{metadata, boundedTransport{public, strict}, unnamed}, 0},
		{"aws metadata", "http://" + awsMetadataHosts[0], awsIdentityTransport{boundedTransport{metadata, awsIdentityPolicy(strict)}, public, unnamed}, 204},
		{"aws public", "https://other.invalid", awsIdentityTransport{metadata, public, getenv}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response, err := client(tc.transport).Get(tc.url)
			if response != nil {
				defer func() { _ = response.Body.Close() }()
			}
			if tc.status == 0 {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("expected denied endpoint, got %v", err)
				}
				return
			}
			if err != nil || response.StatusCode != tc.status {
				t.Fatalf("expected %d, got %v, %v", tc.status, response, err)
			}
		})
	}
}

func TestBoundedTransportPreservesQueryAndRejectsOverflow(t *testing.T) {
	t.Parallel()
	for _, size := range []int{responseLimit, responseLimit + 1} {
		base := roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.RawQuery != "scope=a%2Fb" {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			return reply(200, strings.Repeat("a", size)), nil
		})
		deps := Billing(&egress.Policy{}, base, func(string) string { return "" })
		response, err := client(deps.Public).Get("https://example.invalid/token?scope=a%2Fb")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if len(body) != responseLimit || size == responseLimit && err != nil || size > responseLimit && !errors.Is(err, ErrUnavailable) {
			t.Errorf("%d returned %d, %v", size, len(body), err)
		}
	}
}
