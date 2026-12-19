package cloud

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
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
