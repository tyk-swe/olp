package kernel

import (
	"cmp"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
)

func (s *Admission) BeginRelease(w http.ResponseWriter, r *http.Request) *release.Release {
	return s.begin(w, r).base.release
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,256}$`)

type Identity struct {
	family                      wire.Format
	operation, surface, ingress string
	permit                      *concurrency.Permit
	delegationAssertion         string
	guardrailMetadata           bool
	cacheDirectives             string
	captureHeader               []string
	portkeyNoLog                bool
	id                          string
	durableID                   string
	clientIP                    string
	startedAt                   time.Time
	now                         func() time.Time
	release                     *release.Release
	// trace is the request's observability span; a no-op when tracing is off.
	trace *telemetry.RequestTrace
	// counted, when set, hears each time the request's prompt is counted for a
	// model family. Tests use it to see that a family is counted once.
	counted func(estimate.Family)
}

func (r Identity) identify(family wire.Format, operation, surface, ingress string) Identity {
	identity := r
	identity.family = family
	identity.operation = cmp.Or(operation, family.Operation())
	identity.surface = cmp.Or(surface, family.Surface())
	identity.ingress = cmp.Or(ingress, identity.surface)
	return identity
}

// accountingID is the identity durable records are stored under: the request
// id when this gateway minted it, and a fresh one when the caller named it.
func (r *Identity) accountingID() string {
	return cmp.Or(r.durableID, r.id)
}

func (r *Identity) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

type incoming struct {
	base             Identity
	body             *ingress.MeasuredBody
	callerCredential *callerCredential
}

func (s *Admission) mintedRequest(clientIP string, release *release.Release) incoming {
	return incoming{base: Identity{id: ids.New(), clientIP: clientIP, startedAt: s.Now(), now: s.Now, release: release}}
}

// listsToken reports whether any header value, read as a comma-separated list,
// has the token. A proxy can add its own value ahead of the caller's.
func listsToken(values []string, token string) bool {
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(item), token) {
				return true
			}
		}
	}
	return false
}

// begin assigns the request identity, pins the release, and sets the
// headers every inference response carries.
func (s *Admission) begin(w http.ResponseWriter, r *http.Request) incoming {
	durableID := telemetry.RequestID(r.Context())
	id := r.Header.Get("X-Request-Id")
	if !requestIDPattern.MatchString(id) {
		id = durableID
	}
	h := w.Header()
	h.Set("X-Request-Id", id)
	fault.SetSurfaceRequestID(h, r, id)
	h.Set("Cache-Control", "no-store")
	s.cors(w, r)
	release := s.Runtime.Release()
	var measured *ingress.MeasuredBody
	if release != nil && release.Snapshot().HasBodyLimits() && r.Body != nil && r.Body != http.NoBody {
		measured = &ingress.MeasuredBody{ReadCloser: r.Body, Declared: r.ContentLength}
		r.Body = measured
	}
	return incoming{
		base: Identity{
			id: id, durableID: durableID, clientIP: consumer.ClientIP(r, s.Config.TrustedProxies),
			startedAt: s.Now(), now: s.Now, release: release, trace: telemetry.RequestFromContext(r.Context()), counted: s.counted,
			permit: concurrency.PermitFromContext(r.Context()), delegationAssertion: strings.TrimSpace(r.Header.Get("X-OLP-Agent-Identity")),
			cacheDirectives: strings.Join(r.Header.Values("X-OLP-Cache"), ","), guardrailMetadata: r.Header.Get("X-OLP-Guardrails") == "true",
			captureHeader: slices.Clone(r.Header.Values("X-OLP-Capture")), portkeyNoLog: listsToken(r.Header.Values("X-Portkey-Debug"), "false"),
		},
		callerCredential: readCallerCredential(r.Header), body: measured,
	}
}

func (s *Admission) BrowserOriginAllowed(r *http.Request) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 {
		return false
	}
	return s.allowedOrigin(values[0]) || ingress.SameOrigin(r, values[0]) && values[0] == s.GatewayOrigin(r)
}

func (s *Admission) allowedOrigin(origin string) bool {
	if origin == "" {
		return false
	}
	for _, pattern := range s.Config.CORSAllowedOrigins {
		if pattern == "*" || pattern == origin {
			return true
		}
		scheme, domain, wildcard := strings.Cut(pattern, "://*.")
		if !wildcard {
			continue
		}
		u, err := url.Parse(origin)
		if err == nil && u.Scheme == scheme && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && len(u.Host) > len(domain)+1 && strings.HasSuffix(strings.ToLower(u.Host), "."+strings.ToLower(domain)) {
			return true
		}
	}
	return false
}

func (s *Admission) cors(w http.ResponseWriter, r *http.Request) {
	if !s.allowedOrigin(r.Header.Get("Origin")) {
		return
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", fault.ExposedHeaders(r))
}

func (s *Admission) Preflight(w http.ResponseWriter, r *http.Request) {
	s.cors(w, r)
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	h.Add("Vary", "Access-Control-Request-Headers")
	requested := strings.TrimSpace(strings.Join(r.Header.Values("Access-Control-Request-Headers"), ", "))
	if requested != "" && h.Get("Access-Control-Allow-Origin") != "" {
		h.Set("Access-Control-Allow-Headers", requested)
	} else {
		h.Set("Access-Control-Allow-Headers", "Authorization, Idempotency-Key, X-Api-Key, X-Goog-Api-Key, X-Goog-Api-Client, X-Goog-Upload-Protocol, X-Goog-Upload-Command, X-Goog-Upload-Header-Content-Length, X-Goog-Upload-Header-Content-Type, X-Goog-Upload-Offset, Anthropic-Version, Anthropic-Beta, Anthropic-Dangerous-Direct-Browser-Access, Content-Type, X-Request-Id, X-OLP-Routing, X-OLP-Cache, X-OLP-Capture, x-portkey-debug, OpenAI-Organization, OpenAI-Project, OpenAI-Beta, X-OLP-API-Key, X-OLP-Client-Contract, X-OLP-Route, X-OLP-Attribution, X-OLP-Guardrails, X-OLP-End-User, X-OLP-Provider-Credential, X-OLP-Continuation, X-OLP-Continuation-Handle, X-OLP-Submission-ID, X-OLP-Delegating-Key, X-OLP-Delegation-Consent, X-OLP-Agent-Identity, X-Stainless-Lang, X-Stainless-Package-Version, X-Stainless-OS, X-Stainless-Arch, X-Stainless-Runtime, X-Stainless-Runtime-Version, X-Stainless-Retry-Count, X-Stainless-Timeout, X-Stainless-Helper-Method")
	}
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Admission) Unknown(w http.ResponseWriter, r *http.Request) {
	s.begin(w, r)
	fault.WriteError(w, fault.NotFoundError("not_found", "Unknown endpoint "+r.Method+" "+r.URL.Path+"."))
}

func (s *Admission) UnknownSurface(w http.ResponseWriter, r *http.Request) {
	s.begin(w, r)
	fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown endpoint."), fault.RequestSurface(r))
}

func (s *Admission) GatewayOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else {
		remote, _, err := net.SplitHostPort(r.RemoteAddr)
		addr, parseErr := netip.ParseAddr(remote)
		trusted := false
		if err == nil && parseErr == nil {
			for _, prefix := range s.Config.TrustedProxies {
				if prefix.Contains(addr.Unmap()) {
					trusted = true
					break
				}
			}
		}
		if trusted && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
	}
	return scheme + "://" + r.Host
}
