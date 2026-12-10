package main

import (
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/identity/scim"
)

// Perimeter sets the security headers of every public response before
// admission, routing, or any handler runs, so admission refusals, fallback
// 404s and console errors carry them as well. Handlers may still replace a
// default they own, such as the published contract's revalidating cache or
// the console's script policy.
//
// Browsers get HSTS whenever the public origin is HTTPS; OLP never serves TLS
// itself, so the edge that terminates it is what the header protects. The
// management API is framed nowhere and loads nothing. The console is framed
// nowhere, isolated from other windows, and denied device features it never
// uses. Inference responses stay cross-origin readable for browser SDKs
// through CORS, so they carry no resource policy.
func Perimeter(publicOrigin string, next http.Handler) http.Handler {
	// Configuration validation parses the origin with url.Parse, which
	// lowercases the scheme, so a mixed-case HTTPS origin is valid here.
	origin, err := url.Parse(publicOrigin)
	hsts := err == nil && origin.Scheme == "https"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		switch {
		case surface.Of(r.URL.Path).Inference:
			h.Set("Cache-Control", "no-store")
		case strings.HasPrefix(r.URL.Path, "/api/"), strings.HasPrefix(r.URL.Path, "/scim/"):
			h.Set("Cache-Control", "no-store")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		default:
			h.Set("Referrer-Policy", "same-origin")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), bluetooth=(), hid=()")
		}
		next.ServeHTTP(w, r)
	})
}

// managementNetwork runs before routing, authentication and admission. The
// shared surface table includes console assets and unknown management paths,
// so neither a public auth endpoint nor the SPA bypasses the network policy.
// Private listeners do not use this handler. Unconfigured deployments retain
// the original handler, with no additional work on the inference hot path.
func managementNetwork(allowed, trusted []netip.Prefix, next http.Handler) http.Handler {
	if len(allowed) == 0 {
		return next
	}
	allowed, trusted = slices.Clone(allowed), slices.Clone(trusted)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if surface.Of(r.URL.Path).Inference {
			next.ServeHTTP(w, r)
			return
		}
		addr, err := netip.ParseAddr(consumer.ClientIP(r, trusted))
		if err == nil && addr.Zone() == "" && slices.ContainsFunc(allowed, func(prefix netip.Prefix) bool { return prefix.Contains(addr.Unmap()) }) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		problem := problem.Fail(http.StatusForbidden, "management_ip_not_allowed", "Management access is not allowed from this client address.")
		if strings.HasPrefix(r.URL.Path, "/scim/") {
			scim.WriteSCIMError(w, problem)
		} else {
			httpkit.WriteProblem(w, problem)
		}
	})
}
