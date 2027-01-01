package probe

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/grants"
)

const (
	Timeout     = 15 * time.Second
	bodyLimit   = 1 << 20
	concurrency = 4
)

type NetworkSecrets interface {
	NetworkSecret(ctx context.Context, providerID, credentialID string) ([]byte, error)
}

type Prober struct {
	egress       *egress.Policy
	auth         *connectortransport.Auth
	secrets      NetworkSecrets
	connections  *egress.ConnectionClientCache
	fingerprints *egress.ScopedTransportPool
	slots        chan struct{}
}

func New(policy *egress.Policy, getenv func(string) string, signer connectortransport.Signer, secrets NetworkSecrets) *Prober {
	auth := connectortransport.NewSigningAuth(policy, getenv, signer)
	var fingerprints *egress.ScopedTransportPool
	if policy != nil {
		fingerprints = egress.NewScopedTransportPool(*policy, 128)
	}
	return &Prober{
		egress:       policy,
		auth:         auth,
		secrets:      secrets,
		connections:  egress.NewConnectionClientCache(128),
		fingerprints: fingerprints,
		slots:        make(chan struct{}, concurrency),
	}
}

type Target struct {
	ProviderID  string
	Connection  connection.Prepared
	Credential  []byte
	ProbeModels []string
}

// Budget keeps part of the caller's deadline in reserve for recording the
// outcome.
func Budget(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	reserve := min(Timeout, time.Until(deadline)/2)
	return context.WithDeadline(ctx, deadline.Add(-max(reserve, 0)))
}

func (p *Prober) networkSecret(ctx context.Context, t Target, document connection.Configuration) ([]byte, error) {
	if document.Options.Network == nil || document.Options.Network.CredentialID == "" {
		return nil, nil
	}
	if t.ProviderID == "" {
		return nil, errors.New("provider identity is required for stored network credentials")
	}
	if p.secrets == nil {
		return nil, errors.New("network credential store is unavailable")
	}
	return p.secrets.NetworkSecret(ctx, t.ProviderID, document.Options.Network.CredentialID)
}

func (p *Prober) Client(ctx context.Context, t Target) (*http.Client, error) {
	if p.egress == nil {
		return nil, errors.New("egress policy is unavailable")
	}
	document := t.Connection.Document()
	if len(t.Credential) == 0 && document.CredentialRequired() {
		return nil, errors.New("credential is required for pooled probe client")
	}
	secret, err := p.networkSecret(ctx, t, document)
	if err != nil {
		return nil, err
	}
	identity := cmp.Or(t.ProviderID, "stateless")
	digest := sha256.Sum256(t.Credential)
	scope := identity + "/" + document.Fingerprint() + "/" + hex.EncodeToString(digest[:])
	if document.Kind == connectors.KindPlugin && document.AuthMode == connectors.AuthGrant && p.fingerprints != nil {
		if profile := grants.FingerprintProfile(document.ProfileID); profile != egress.ProfileDefault {
			return p.fingerprints.Client(
				scope,
				egress.FingerprintConfig{Profile: profile},
				egress.WithConnectionOptions(document.Options.Network),
				egress.WithNetworkSecret(secret),
				egress.WithResponseHeaderTimeout(Timeout),
			)
		}
	}
	return p.connections.ClientScoped(scope, *p.egress, document.Options.Network, secret, Timeout)
}

// EphemeralClient builds a dedicated unpooled HTTP client for one-shot
// operations such as OAuth enrollment, device polling, and credential import.
// Callers must pass a non-empty operation scope key and call
// client.CloseIdleConnections() when finished.
func (p *Prober) EphemeralClient(ctx context.Context, t Target, scopeKey string) (*http.Client, error) {
	if p.egress == nil {
		return nil, errors.New("egress policy is unavailable")
	}
	if scopeKey == "" || strings.TrimSpace(scopeKey) != scopeKey {
		return nil, errors.New("ephemeral client scope key is required")
	}
	document := t.Connection.Document()
	secret, err := p.networkSecret(ctx, t, document)
	if err != nil {
		return nil, err
	}
	if document.Kind == connectors.KindPlugin && document.AuthMode == connectors.AuthGrant {
		if profile := grants.FingerprintProfile(document.ProfileID); profile != egress.ProfileDefault {
			return p.egress.FingerprintClient(
				scopeKey,
				egress.FingerprintConfig{Profile: profile},
				egress.WithConnectionOptions(document.Options.Network),
				egress.WithNetworkSecret(secret),
				egress.WithResponseHeaderTimeout(Timeout),
			)
		}
	}
	return p.egress.ConnectionClient(document.Options.Network, secret, Timeout)
}

type request struct {
	method         string
	path           string
	body           []byte
	contentType    string
	signingService string
	header         http.Header
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (p *Prober) call(ctx context.Context, t Target, method, path string, body []byte) (response, error) {
	return p.do(ctx, t, request{method: method, path: path, body: body})
}

func (p *Prober) do(ctx context.Context, t Target, r request) (response, error) {
	base, err := p.egress.ValidateEndpoint(config.Value(t.Connection.Document().Endpoint))
	if err != nil {
		return response{}, &Failure{Reason: InvalidEndpoint, Detail: err.Error()}
	}
	endpoint, err := p.resolve(base, r.path)
	if err != nil {
		return response{}, err
	}
	ctx, release, err := p.slot(ctx)
	if err != nil {
		return response{}, err
	}
	defer release()
	var reader io.Reader
	if r.body != nil {
		reader = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, endpoint, reader)
	if err != nil {
		return response{}, err
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "olp/probe")
	if r.body != nil {
		req.Header.Set("Content-Type", cmp.Or(r.contentType, "application/json"))
	}
	maps.Copy(req.Header, r.header)
	transport := t.Connection.Transport()
	transport.SigningService = r.signingService
	_, err = p.auth.Apply(ctx, req, transport, t.Credential, r.body)
	switch {
	case errors.Is(err, connectortransport.ErrSigningUnavailable):
		return response{}, &Failure{Reason: UpstreamUnavailable, Detail: err.Error()}
	case err != nil:
		return response{}, &Failure{Reason: CredentialInvalid, Detail: err.Error()}
	}
	mergeAnthropicBeta(req.Header, r.header)
	client, err := p.Client(ctx, t)
	if err != nil {
		return response{}, &Failure{Reason: NetworkCredentialInvalid, Detail: "The configured provider network connection is unavailable."}
	}
	resp, err := client.Do(req)
	if err != nil {
		return response{}, Classify(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil {
		return response{status: resp.StatusCode, header: resp.Header.Clone()}, Classify(err)
	}
	if len(data) > bodyLimit {
		return response{status: resp.StatusCode, header: resp.Header.Clone()}, &Failure{Reason: UpstreamResponseTooLarge, Detail: "The upstream response exceeded the probe body limit."}
	}
	return response{status: resp.StatusCode, header: resp.Header.Clone(), body: data}, nil
}

func (p *Prober) resolve(base *url.URL, path string) (string, error) {
	if !strings.HasPrefix(path, "https://") && !strings.HasPrefix(path, "http://") {
		return base.String() + path, nil
	}
	u, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	u.RawQuery = ""
	if _, err := p.egress.ValidateEndpoint(u.String()); err != nil {
		return "", err
	}
	return path, nil
}

func anthropicFilesBeta() http.Header {
	return http.Header{"Anthropic-Beta": {"files-api-2025-04-14"}}
}

func mergeAnthropicBeta(dst, required http.Header) {
	reqValues := required.Values("Anthropic-Beta")
	if len(reqValues) == 0 {
		return
	}
	var joined []string
	for _, values := range [...][]string{dst.Values("Anthropic-Beta"), reqValues} {
		for _, raw := range values {
			for entry := range strings.SplitSeq(raw, ",") {
				if entry = strings.TrimSpace(entry); entry != "" && !slices.Contains(joined, entry) {
					joined = append(joined, entry)
				}
			}
		}
	}
	if len(joined) > 0 {
		dst.Set("Anthropic-Beta", strings.Join(joined, ","))
	}
}

func (p *Prober) slot(ctx context.Context) (context.Context, func(), error) {
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx, func() {}, ctx.Err()
	}
	bounded, cancel := context.WithTimeout(ctx, Timeout)
	return bounded, func() { cancel(); <-p.slots }, nil
}
