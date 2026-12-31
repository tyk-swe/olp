package kernel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type boundExchange struct {
	egress *egress.Policy
	auth   *transport.Auth
	call   *Run
	config connectors.Config
	target invoke.Binding
	state  *attemptState
}

func (s *Services) bindExchange(x *Run, provider *routing.Provider, slot routing.Slot, model string, config connectors.Config, state *attemptState) *boundExchange {
	return &boundExchange{egress: s.Egress, auth: s.auth, call: x, config: config, target: s.targetBinding(x, provider, slot, model), state: state}
}

func (e *boundExchange) validateBaseEndpoint(endpoint string) error {
	_, err := e.egress.ValidateEndpoint(endpoint)
	return err
}

func (e *boundExchange) validateEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	parsed.RawQuery, parsed.Fragment, parsed.RawFragment = "", "", ""
	return e.validateBaseEndpoint(parsed.String())
}

func (e *boundExchange) request(ctx context.Context, method, endpoint string, body io.Reader, header http.Header) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	request.Header = header.Clone()
	return request, nil
}

func (e *boundExchange) trace(request *http.Request) *http.Request {
	if e.state == nil {
		return request
	}
	return request.WithContext(httptrace.WithClientTrace(request.Context(), e.state.trace()))
}

func (e *boundExchange) authenticate(ctx context.Context, request *http.Request, body []byte) error {
	credential, err := e.target.Credential(ctx)
	e.call.mu.Lock()
	e.call.Plan.Leg.grantGeneration = credential.Generation
	e.call.mu.Unlock()
	if err != nil {
		return err
	}
	applied, err := e.auth.Apply(ctx, request, e.config, credential.Secret, body)
	e.call.mu.Lock()
	e.call.Accounting.sensitive.Include(applied)
	e.call.mu.Unlock()
	return err
}

func (e *boundExchange) client(ctx context.Context) (*http.Client, error) {
	return e.target.Client(ctx)
}

func (e *boundExchange) dispatchClient(ctx context.Context) (*http.Client, error) {
	return e.target.Client(ctx)
}

func (e *boundExchange) do(client *http.Client, request *http.Request) (*http.Response, error) {
	response, err := client.Do(e.trace(request))
	if e.state != nil && response != nil {
		e.state.dispatched.Store(true)
	}
	return response, err
}

func parseUpstreamRejection(resp *http.Response, cfg connectors.Config, x *Run, state *attemptState, now func() time.Time) (string, *AttemptFailure) {
	var raw []byte
	if resp.Body != nil {
		raw, _ = io.ReadAll(io.LimitReader(resp.Body, ErrorBodyLimit))
		_ = resp.Body.Close()
	}
	status, stated := cfg.Rejection(resp.StatusCode, resp.Header, raw)
	x.mu.Lock()
	redacted := x.Accounting.redacted(stated)
	x.mu.Unlock()
	failure := &AttemptFailure{Status: status, upstream: redacted}
	class := state.rejected(status, failure.upstream)
	failure.class = class
	if class == classRateLimit || (class == ClassUpstreamServer && (status == http.StatusServiceUnavailable || status == fault.StatusOverloaded)) {
		failure.retryAfter = upstream.RetryAfter(resp.Header.Get("Retry-After"), now())
	}
	return class, failure
}

func (s *Services) targetResolver() invoke.Resolver {
	return invoke.Resolver{Credentials: s.Runtime, Policy: s.Egress, Connections: s.connections, DefaultClient: s.client, HeaderTimeout: UpstreamHeaderTimeout}
}

func (s *Services) targetBinding(x *Run, provider *routing.Provider, slot routing.Slot, model string) invoke.Binding {
	var caller invoke.CallerCredential
	if x.lineage.origin != "probe" {
		caller = x.CallerSecret
	}
	return s.targetResolver().Bind(x.Identity.release, invoke.Target{Provider: *provider, Slot: slot, Model: model}, caller)
}

func (s *Services) slotSecret(ctx context.Context, x *Run, slot routing.Slot, provider *routing.Provider, model string) ([]byte, error) {
	credential, err := s.targetBinding(x, provider, slot, model).Credential(ctx)
	x.Plan.Leg.grantGeneration = credential.Generation
	return credential.Secret, err
}

// applySlotCredential prepares an upstream request with a credential slot:
// the credential source serves the slot's secret, then the connector hosts,
// authenticates and signs the request. It records the values to redact. The
// caller classifies a failure of either step alike, so a secret read the
// context interrupted is not blamed on the credential.
func (s *Services) applySlotCredential(ctx context.Context, x *Run, req *http.Request, cfg connectors.Config, slot routing.Slot, body []byte, provider *routing.Provider, model string) error {
	return s.bindExchange(x, provider, slot, model, cfg, nil).authenticate(ctx, req, body)
}

func (s *Services) providerNetworkSecret(ctx context.Context, pinned *release.Release, provider *routing.Provider) ([]byte, error) {
	return s.targetResolver().Bind(pinned, invoke.Target{Provider: *provider}, nil).NetworkSecret(ctx)
}

// PinEligibility reports whether a pinned slot's credential version and its
// provider's network credential may still serve.
func (s *Services) PinEligibility(p *Pin) routing.Eligibility {
	if p.Slot.CredentialID != nil {
		if eligibility := s.Runtime.Eligibility(*p.Slot.CredentialID); eligibility != routing.Eligible {
			return eligibility
		}
	}
	if p.Provider.Network != nil && p.Provider.Network.CredentialID != "" {
		return s.Runtime.Eligibility(p.Provider.Network.CredentialID)
	}
	return routing.Eligible
}

func providerConnectionScope(provider *routing.Provider, slot routing.Slot) string {
	return (invoke.Target{Provider: *provider, Slot: slot}).ConnectionScope()
}

func (s *Services) ResolveSlotSecrets(ctx context.Context, x *Run, slot routing.Slot, provider *routing.Provider, model string) ([]byte, []byte, string, error) {
	secret, err := s.slotSecret(ctx, x, slot, provider, model)
	if err != nil {
		return nil, nil, "", err
	}
	networkSecret, err := s.providerNetworkSecret(ctx, x.Identity.release, provider)
	if err != nil {
		return nil, nil, "", err
	}
	return secret, networkSecret, providerConnectionScope(provider, slot), nil
}

func (s *Services) providerClient(ctx context.Context, pinned *release.Release, provider *routing.Provider, slot routing.Slot) (*http.Client, error) {
	return s.targetResolver().Bind(pinned, invoke.Target{Provider: *provider, Slot: slot}, nil).Client(ctx)
}
