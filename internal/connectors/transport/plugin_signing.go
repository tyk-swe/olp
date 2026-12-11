package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/plugin/abi"
	"golang.org/x/net/http/httpguts"
)

type Signer interface {
	Sign(ctx context.Context, digest string, request abi.SignRequest, secrets []string) (abi.SignResult, error)
}

const maxSignedHeaders = 16

var ErrSigningUnavailable = errors.New("the plugin's signing hook is unavailable")

func signPlugin(p *connectors.PluginProfile, ctx context.Context, signer Signer, options map[string]string, req *http.Request, credential, body []byte, secrets []string) ([]string, error) {
	if !p.RequiresSigning() {
		return nil, nil
	}
	if signer == nil {
		return nil, fmt.Errorf("%w: this process runs no plugin signing hooks", ErrSigningUnavailable)
	}
	token, _, err := pluginCredential(p, credential)
	if err != nil {
		return nil, err
	}
	profile := p.Profile()
	result, err := signer.Sign(ctx, profile.Revision, abi.SignRequest{
		Profile: profile.ID, Options: options, Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: body, Credential: token,
	}, secrets)
	if err != nil {
		if reported, ok := errors.AsType[*abi.Error](err); ok && reported.Code != abi.CodeInternal {
			return nil, fmt.Errorf("%w: the plugin's signing hook failed: %w", connectors.ErrAuthentication, err)
		}
		return nil, fmt.Errorf("%w: the plugin's signing hook failed: %w", ErrSigningUnavailable, err)
	}
	if len(result.Headers) > maxSignedHeaders {
		return nil, fmt.Errorf("%w: the plugin's signing hook returned more than %d headers", ErrSigningUnavailable, maxSignedHeaders)
	}
	signed := make([]string, 0, len(result.Headers))
	for _, name := range slices.Sorted(maps.Keys(result.Headers)) {
		value := result.Headers[name]
		if !connectors.ConfigurableHeader(name) || slices.ContainsFunc(profile.SemanticHeaders, func(semantic string) bool { return strings.EqualFold(semantic, name) }) ||
			len(req.Header.Values(name)) > 0 || !httpguts.ValidHeaderFieldValue(value) {
			return nil, fmt.Errorf("%w: the plugin's signing hook returned a header which a signature can't add", ErrSigningUnavailable)
		}
		req.Header.Set(name, value)
		signed = append(signed, value)
	}
	return signed, nil
}

func host(c connectors.Config, req *http.Request, credential []byte) ([]string, error) {
	if err := c.ApplySemantic(req); err != nil {
		return nil, err
	}
	for name, value := range vendors.HeadersFor(c.VendorID) {
		req.Header.Set(name, value)
	}
	if c.Plugin != nil {
		token, facts, err := pluginCredential(c.Plugin, credential)
		if err != nil {
			return nil, err
		}
		return c.Plugin.Place(req, token, facts, c.PluginOptions)
	}
	return nil, nil
}

func pluginCredential(p *connectors.PluginProfile, secret []byte) (string, map[string]string, error) {
	if p.RequiresGrant() {
		var grant connectors.GrantCredential
		if json.Unmarshal(secret, &grant) != nil || !p.AcceptsGrant(grant) || !validToken(grant.AccessToken) {
			return "", nil, connectors.ErrCredentialRejected
		}
		return grant.AccessToken, grant.Facts, nil
	}
	token := string(secret)
	if !validToken(token) {
		return "", nil, connectors.ErrCredentialRejected
	}
	return token, nil, nil
}

func validToken(token string) bool { return token != "" && !strings.ContainsAny(token, "\r\n\x00") }
