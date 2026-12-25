package consumer

import (
	"context"
	"errors"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
)

type Authenticator interface {
	Authenticate(secret string) (*keyauthority.Authority, error)
}

type ContextAuthenticator interface {
	AuthenticateContext(ctx context.Context, secret string) (*keyauthority.Authority, error)
}

type DelegationAuthenticator interface {
	AuthenticateDelegation(context.Context, string, string) (*keyauthority.Authority, error)
}

type TaskCapabilityAuthenticator interface {
	AuthenticateTaskCapability(context.Context, string) (*keyauthority.Authority, error)
}

type EndUserDigester interface {
	EndUserDigest(*string, string) string
}

type Failure struct {
	Status  int
	Code    string
	Message string
}

func HeaderEndUserDigest(auth Authenticator, r *http.Request, authority keyauthority.Authority) (string, *Failure) {
	values := r.Header.Values("X-OLP-End-User")
	if authority.Policy.EndUserSource == nil || *authority.Policy.EndUserSource != "header" || len(values) != 1 || !keyauthority.ValidEndUserIdentifier(values[0]) {
		return "", &Failure{Status: http.StatusBadRequest, Code: "invalid_end_user", Message: "Provide an end-user machine token of 1-128 characters in the key's configured source."}
	}
	digester, ok := auth.(EndUserDigester)
	if !ok {
		return "", &Failure{Status: http.StatusServiceUnavailable, Code: "authority_unavailable", Message: "End-user identity is unavailable."}
	}
	return digester.EndUserDigest(authority.ProjectID, values[0]), nil
}

func Bearer(header string) (string, bool) {
	if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
		return "", false
	}
	return strings.TrimSpace(header[7:]), true
}

func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	isTrusted := func(a netip.Addr) bool {
		return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
	}
	if !isTrusted(addr) {
		return addr.String()
	}
	chain := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, c := range slices.Backward(chain) {
		hop, err := netip.ParseAddr(strings.TrimSpace(c))
		if err != nil {
			break
		}
		if !isTrusted(hop) {
			return hop.String()
		}
		addr = hop
	}
	return addr.String()
}

func CheckAddress(authority keyauthority.Authority, r *http.Request, trusted []netip.Prefix) *Failure {
	if len(authority.Policy.AllowedCIDRs) != 0 && !authority.AllowsClientIP(ClientIP(r, trusted)) {
		return &Failure{Status: http.StatusForbidden, Code: "ip_not_allowed", Message: "This API key does not allow the client address."}
	}
	return nil
}

func Authenticate(auth Authenticator, r *http.Request, token, scope string, trusted []netip.Prefix, now time.Time) (keyauthority.Authority, *Failure) {
	if auth == nil || token == "" {
		return keyauthority.Authority{}, &Failure{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "Provide an API key as a Bearer token in the Authorization header."}
	}
	authority, err := authenticate(auth, r, token, scope)
	switch {
	case errors.Is(err, release.ErrStaleAuthority):
		return keyauthority.Authority{}, &Failure{Status: http.StatusServiceUnavailable, Code: "authority_unavailable", Message: "Key authority is unavailable; retry shortly."}
	case errors.Is(err, release.ErrPausedKey):
		return keyauthority.Authority{}, &Failure{Status: http.StatusForbidden, Code: "api_key_paused", Message: "This API key is paused."}
	case err != nil || authority == nil:
		return keyauthority.Authority{}, &Failure{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "Incorrect API key provided."}
	case authority.RevokedAt != nil:
		return keyauthority.Authority{}, &Failure{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "This API key has been revoked."}
	case authority.PausedAt != nil:
		return keyauthority.Authority{}, &Failure{Status: http.StatusForbidden, Code: "api_key_paused", Message: "This API key is paused."}
	case authority.ExpiresAt != nil && !authority.ExpiresAt.After(now):
		return keyauthority.Authority{}, &Failure{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "This API key has expired."}
	case !slices.Contains(authority.Policy.Scopes, scope):
		return keyauthority.Authority{}, &Failure{Status: http.StatusForbidden, Code: "permission_denied", Message: "This API key does not have the " + scope + " scope."}
	}
	if failure := CheckAddress(*authority, r, trusted); failure != nil {
		return keyauthority.Authority{}, failure
	}
	return *authority, nil
}

func authenticate(auth Authenticator, r *http.Request, token, scope string) (*keyauthority.Authority, error) {
	if strings.HasPrefix(token, "olpt_") {
		capability, ok := auth.(TaskCapabilityAuthenticator)
		if !ok || (scope != "inference" && scope != "tools") {
			return nil, release.ErrInvalidKey
		}
		return capability.AuthenticateTaskCapability(r.Context(), token)
	}
	if !strings.HasPrefix(token, "olpd_") {
		if ctxAuth, ok := auth.(ContextAuthenticator); ok {
			return ctxAuth.AuthenticateContext(r.Context(), token)
		}
		return auth.Authenticate(token)
	}
	delegation, ok := auth.(DelegationAuthenticator)
	if !ok || (scope != "inference" && scope != "tools" && scope != "agents") {
		return nil, release.ErrInvalidKey
	}
	return delegation.AuthenticateDelegation(r.Context(), token, strings.TrimSpace(r.Header.Get("X-OLP-Agent-Identity")))
}
