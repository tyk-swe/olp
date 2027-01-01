package code

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func (a *codeAttempt) headers(source http.Header) http.Header {
	h := wire.ForwardHeaders(source, true)
	// Pi sends its session in the generic affinity header for custom providers.
	if a.adapter == code.AdapterOpenCodeGo && h.Get("X-Opencode-Session") == "" && a.nativeClient == adapter.ClientPi {
		if session := h.Get("X-Session-Affinity"); session != "" {
			h.Set("X-Opencode-Session", session)
		}
	}
	if profile := a.targetCloakProfile(); profile != "" && profile != cloak.ProfileNone {
		h = cloak.SanitizeCrossClientHeaders(h, profile)
	}
	for name, values := range a.auth.Headers {
		if strings.EqualFold(name, "Anthropic-Beta") {
			for _, token := range values {
				if !slices.ContainsFunc(strings.Split(strings.Join(h.Values(name), ","), ","), func(s string) bool { return strings.TrimSpace(s) == token }) {
					h.Set(name, strings.Join(append(h.Values(name), token), ","))
				}
			}
			continue
		}
		h[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
	if a.forwarder != nil {
		a.forwarder.cloakEngine().FilterHeaderBetas(h, a.upstreamKey())
	}
	if a.identityOriginator != "" && !slices.ContainsFunc(h.Values("Originator"), func(value string) bool { return strings.TrimSpace(value) != "" }) {
		h.Set("Originator", a.identityOriginator)
	}
	if _, present := h["User-Agent"]; !present {
		h["User-Agent"] = []string{""}
	}
	return h
}

func (f *Forwarder) codeEndpoint(cfg routing.Configuration, path, query string) (string, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", code.Refuse(502, "code_connection_invalid")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + path
	u.RawPath = ""
	if _, err := f.egress.ValidateEndpoint(u.String()); err != nil {
		return "", code.Refuse(502, "code_egress_refused")
	}
	u.RawQuery = query
	return u.String(), nil
}

func (f *Forwarder) resolveNetworkSecret(ctx context.Context, rel *release.Release, cfg routing.Configuration, providerID string) ([]byte, error) {
	network := cfg.Options.Network
	if network == nil || network.CredentialID == "" {
		return nil, nil
	}
	secret, err := f.runtime.NetworkSecret(ctx, rel, providerID, network.CredentialID)
	if err != nil {
		return nil, code.Refuse(503, "code_network_credential_unavailable")
	}
	return secret, nil
}

func (f *Forwarder) codePooledClient(ctx context.Context, rel *release.Release, attempt *codeAttempt, fp egress.FingerprintConfig) (*http.Client, bool, error) {
	return f.pooledClient(ctx, rel, attempt.config, attempt.permit.Account.ProviderID, attempt.scopeKey(), fp)
}

func (f *Forwarder) pooledClient(ctx context.Context, rel *release.Release, cfg routing.Configuration, providerID, scope string, fp egress.FingerprintConfig) (*http.Client, bool, error) {
	secret, err := f.resolveNetworkSecret(ctx, rel, cfg, providerID)
	if err != nil {
		return nil, false, err
	}
	if f.pool == nil {
		client, rawErr := f.egress.RawConnectionClient(cfg.Options.Network, secret, f.headerTimeout)
		if rawErr != nil {
			return nil, false, code.Refuse(502, "code_connection_invalid")
		}
		return client, false, nil
	}
	client, err := f.pool.Client(
		scope,
		fp,
		egress.WithConnectionOptions(cfg.Options.Network),
		egress.WithNetworkSecret(secret),
		egress.WithResponseHeaderTimeout(f.headerTimeout),
	)
	if err != nil {
		return nil, false, code.Refuse(502, "code_connection_invalid")
	}
	return client, true, nil
}

func (f *Forwarder) codeWebSocketClient(ctx context.Context, rel *release.Release, attempt *codeAttempt) (*http.Client, error) {
	secret, err := f.resolveNetworkSecret(ctx, rel, attempt.config, attempt.permit.Account.ProviderID)
	if err != nil {
		return nil, err
	}
	fp := codeWebSocketFingerprintConfig(attempt.adapter)
	client, err := f.egress.FingerprintClient(
		attempt.scopeKey(),
		fp,
		egress.WithConnectionOptions(attempt.config.Options.Network),
		egress.WithNetworkSecret(secret),
		egress.WithResponseHeaderTimeout(f.headerTimeout),
	)
	if err != nil {
		return nil, code.Refuse(502, "code_connection_invalid")
	}
	return client, nil
}

func codeWebSocketFingerprintConfig(adapter code.Adapter) egress.FingerprintConfig {
	fp := egress.FingerprintConfig{
		Profile:            egress.ProfileHTTP1Strict,
		DisableCompression: true,
		RawRedirects:       true,
	}
	if adapter == code.AdapterCodex {
		fp.Profile = egress.ProfileChromeHTTP1
		fp.HeaderOrder = cloak.CodexWireHeaderOrder
		fp.HeaderOrderKey = "codex-cli"
	}
	return fp
}
