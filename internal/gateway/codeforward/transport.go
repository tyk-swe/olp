package codeforward

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func (a *codeAttempt) headers(source http.Header) http.Header {
	h := codewire.ForwardHeaders(source, true)
	for name, values := range a.auth.Headers {
		if strings.EqualFold(name, "Anthropic-Beta") {
			h[http.CanonicalHeaderKey(name)] = []string{strings.Join(slices.Concat(h.Values(name), values), ",")}
			continue
		}
		h[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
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
		return "", codemode.Refuse(502, "code_connection_invalid")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + path
	u.RawPath = ""
	if _, err := f.egress.ValidateEndpoint(u.String()); err != nil {
		return "", codemode.Refuse(502, "code_egress_refused")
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
		return nil, codemode.Refuse(503, "code_network_credential_unavailable")
	}
	return secret, nil
}

func (f *Forwarder) codeClient(ctx context.Context, rel *release.Release, cfg routing.Configuration, providerID string) (*http.Client, error) {
	secret, err := f.resolveNetworkSecret(ctx, rel, cfg, providerID)
	if err != nil {
		return nil, err
	}
	client, err := f.egress.RawConnectionClient(cfg.Options.Network, secret, f.headerTimeout)
	if err != nil {
		return nil, codemode.Refuse(502, "code_connection_invalid")
	}
	return client, nil
}

func (f *Forwarder) codePooledClient(ctx context.Context, rel *release.Release, attempt *codeAttempt, fp egress.FingerprintConfig) (*http.Client, bool, error) {
	secret, err := f.resolveNetworkSecret(ctx, rel, attempt.config, attempt.providerID())
	if err != nil {
		return nil, false, err
	}
	if f.pool == nil {
		client, rawErr := f.egress.RawConnectionClient(attempt.config.Options.Network, secret, f.headerTimeout)
		if rawErr != nil {
			return nil, false, codemode.Refuse(502, "code_connection_invalid")
		}
		return client, false, nil
	}
	client, err := f.pool.Client(
		attempt.scopeKey(),
		fp,
		egress.WithConnectionOptions(attempt.config.Options.Network),
		egress.WithNetworkSecret(secret),
		egress.WithResponseHeaderTimeout(f.headerTimeout),
	)
	if err != nil {
		return nil, false, codemode.Refuse(502, "code_connection_invalid")
	}
	return client, true, nil
}

func (f *Forwarder) codeWebSocketClient(ctx context.Context, rel *release.Release, attempt *codeAttempt) (*http.Client, error) {
	secret, err := f.resolveNetworkSecret(ctx, rel, attempt.config, attempt.providerID())
	if err != nil {
		return nil, err
	}
	fp := egress.FingerprintConfig{
		Profile:            egress.ProfileHTTP1Strict,
		DisableCompression: true,
		RawRedirects:       true,
	}
	client, err := f.egress.FingerprintClient(
		attempt.scopeKey(),
		fp,
		egress.WithConnectionOptions(attempt.config.Options.Network),
		egress.WithNetworkSecret(secret),
		egress.WithResponseHeaderTimeout(f.headerTimeout),
	)
	if err != nil {
		return nil, codemode.Refuse(502, "code_connection_invalid")
	}
	return client, nil
}
