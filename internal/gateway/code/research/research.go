package research

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

const researchTimeout = 2 * time.Minute

type Authorizer interface {
	AuthorizeResearch(context.Context, routing.Configuration, code.Account, string) (code.Authorization, error)
}

type Ledger interface {
	AuthorizeResearch(context.Context, code.Route, string, string, string) (authority.Authority, code.Account, error)
	ResearchSession(context.Context, string, code.ResearchSessionBinding) (string, error)
	CreateResearchSession(context.Context, code.ResearchSessionBinding, string) (string, error)
	DeleteResearchSession(context.Context, string, string) error
}
type Runtime interface {
	Release() *release.Release
	NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error)
}

type Dependencies struct {
	Ledger        Ledger
	Authorizer    Authorizer
	Runtime       Runtime
	Admission     *quota.Admission
	Gate          *ingress.Gate
	Egress        *egress.Policy
	Log           *slog.Logger
	Now           func() time.Time
	MaxBodyBytes  int64
	HeaderTimeout time.Duration
}

type Handler struct {
	ledger        Ledger
	authorizer    Authorizer
	runtime       Runtime
	admission     *quota.Admission
	gate          *ingress.Gate
	egress        *egress.Policy
	log           *slog.Logger
	now           func() time.Time
	maxBody       int64
	headerTimeout time.Duration
}

func New(deps Dependencies) *Handler {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	return &Handler{
		ledger: deps.Ledger, authorizer: deps.Authorizer, runtime: deps.Runtime,
		admission: deps.Admission, gate: deps.Gate, egress: deps.Egress, log: deps.Log,
		now: now, maxBody: surface.LowerBodyLimit(maxRequest, &deps.MaxBodyBytes), headerTimeout: deps.HeaderTimeout,
	}
}

type researchIngress struct {
	authority authority.Authority
	release   *release.Release
	route     code.Route
	service   string
	session   string
	method    string
	body      []byte
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	refuse := func(err error) { requestpolicy.WriteError(w, r, err) }
	if !h.gate.Admit(r.Context()) {
		refuse(code.Refuse(503, "code_overloaded"))
		return
	}
	defer h.gate.Release(r.Context())
	in, err := h.admitResearchRequest(w, r)
	if err != nil {
		refuse(err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), researchTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	// filterRequest has already restricted notifications to the supported lifecycle
	// and progress methods. They cannot start tool work.
	attempt, err := h.prepareResearch(r, in.release, in.route, in.service, in.authority, strings.HasPrefix(in.method, "notifications/"))
	if err != nil {
		refuse(err)
		return
	}
	defer attempt.finish(ctx)
	lastEvent, upstreamSession, done, err := h.resolveResearchSession(ctx, w, r, in, attempt)
	if err != nil {
		refuse(err)
		return
	}
	if done {
		return
	}
	h.dispatchResearch(ctx, w, r, in, attempt, lastEvent, upstreamSession, refuse)
}

func (h *Handler) admitResearchRequest(w http.ResponseWriter, r *http.Request) (researchIngress, error) {
	if !researchOriginAllowed(r) || r.URL.RawPath != "" || r.URL.RawQuery != "" {
		return researchIngress{}, code.Refuse(403, "code_research_origin_denied")
	}
	if r.Method != http.MethodPost && r.Method != http.MethodGet && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "POST, GET, DELETE")
		return researchIngress{}, code.Refuse(405, "code_research_method_denied")
	}
	authority, failure := h.gate.Authenticate(r, "inference")
	if failure != nil {
		return researchIngress{}, code.Refuse(failure.Status, "code_authentication_refused")
	}
	rel := h.runtime.Release()
	if rel == nil || rel.Snapshot() == nil {
		return researchIngress{}, code.Refuse(503, "code_research_unavailable")
	}
	route, found := rel.Snapshot().FindCodeRoute(r.PathValue("slug"))
	service := r.PathValue("service")
	if !found || !route.Enabled || !route.Tools.Enables(service) || !authority.Allows("inference", route.Slug, &route.ProjectID, h.now()) {
		return researchIngress{}, code.Refuse(404, "code_research_disabled")
	}
	if h.ledger == nil || h.authorizer == nil {
		return researchIngress{}, code.Refuse(503, "code_research_unavailable")
	}
	session := r.Header.Get("Mcp-Session-Id")
	for _, name := range []string{"Mcp-Session-Id", "Mcp-Protocol-Version"} {
		if values := r.Header.Values(name); len(values) > 1 || len(values) == 1 && !validSession(values[0]) {
			return researchIngress{}, code.Refuse(400, "code_research_header_invalid")
		}
	}
	body, method, err := h.readResearchBody(w, r, route, service, session)
	if err != nil {
		return researchIngress{}, err
	}
	return researchIngress{authority: authority, release: rel, route: route, service: service, session: session, method: method, body: body}, nil
}

func (h *Handler) readResearchBody(w http.ResponseWriter, r *http.Request, route code.Route, service, session string) ([]byte, string, error) {
	if r.Method != http.MethodPost {
		return nil, "", nil
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "" && media != "application/json" && !strings.HasSuffix(media, "+json") {
		return nil, "", code.Refuse(415, "code_research_content_type_invalid")
	}
	limit := surface.LowerBodyLimit(h.maxBody, route.MaxBodyBytes)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
	raw, err := httpwire.Decode(r.Body, r.Header.Get("Content-Encoding"), limit)
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	if errors.Is(err, httpwire.ErrEncodingUnsupported) {
		return nil, "", code.Refuse(415, "code_research_content_type_invalid")
	}
	if err != nil {
		return nil, "", code.Refuse(413, "code_research_body_invalid")
	}
	body, method, err := filterRequest(raw, service)
	if err != nil {
		if errors.Is(err, errProtocol) {
			return nil, "", code.Refuse(400, "code_research_message_invalid")
		}
		return nil, "", err
	}
	if method == "initialize" && session != "" {
		return nil, "", code.Refuse(400, "code_research_session_invalid")
	}
	return body, method, nil
}

func (h *Handler) resolveResearchSession(ctx context.Context, w http.ResponseWriter, r *http.Request, in researchIngress, attempt *researchAttempt) (string, string, bool, error) {
	if in.method != "initialize" && in.session == "" {
		return "", "", false, code.Refuse(400, "code_research_session_required")
	}
	lastEvent := ""
	if values := r.Header.Values("Last-Event-Id"); len(values) != 0 {
		if len(values) != 1 || r.Method != http.MethodGet || in.session == "" {
			return "", "", false, code.Refuse(400, "code_research_resume_invalid")
		}
		opened, err := openEventID(in.session, values[0], attempt.auth.Headers.Get("Authorization"))
		if err != nil {
			return "", "", false, code.Refuse(400, "code_research_resume_invalid")
		}
		lastEvent = opened
	}
	upstreamSession := ""
	if in.session != "" {
		resolved, err := h.ledger.ResearchSession(ctx, in.session, attempt.binding)
		if err != nil {
			return "", "", false, err
		}
		upstreamSession = resolved
	}
	if r.Method == http.MethodDelete && upstreamSession == "" {
		// Stateless vendors have no session to terminate. Retire the local
		// authorization state without requiring an upstream DELETE capability.
		if err := h.ledger.DeleteResearchSession(ctx, in.session, attempt.binding.APIKeyID); err != nil {
			return "", "", false, err
		}
		attempt.dispatched = true // Count the completed request in rate limits.
		w.WriteHeader(http.StatusNoContent)
		return "", "", true, nil
	}
	return lastEvent, upstreamSession, false, nil
}

func (h *Handler) dispatchResearch(ctx context.Context, w http.ResponseWriter, r *http.Request, in researchIngress, attempt *researchAttempt, lastEvent, upstreamSession string, refuse func(error)) {
	target := code.ResearchEndpoint(in.service)
	if _, err := h.egress.ValidateEndpoint(target); err != nil {
		refuse(code.Refuse(502, "code_egress_refused"))
		return
	}
	client, err := h.client(ctx, in.release, attempt.config, attempt.account.ProviderID)
	if err != nil {
		refuse(err)
		return
	}
	defer client.CloseIdleConnections()
	request, err := buildResearchUpstreamRequest(ctx, r, target, in.body, attempt.auth.Headers, lastEvent, upstreamSession)
	if err != nil {
		refuse(err)
		return
	}
	attempt.dispatched = true
	response, err := client.Do(request)
	if err != nil {
		// Dispatch is never replayed, even if no response headers arrived.
		refuse(code.Refuse(502, "code_research_upstream_unavailable"))
		return
	}
	defer func() { _ = response.Body.Close() }()
	session, err := h.applyResearchSessionResponse(ctx, w, r, in, attempt, response, upstreamSession)
	if err != nil {
		refuse(err)
		return
	}
	initialized := false
	if in.method == "initialize" && session != "" {
		defer func() {
			if !initialized {
				// Client cancellation and transport failure must not strand a
				// tentative handshake in the key'f bounded session allowance.
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				defer cancel()
				if err := h.ledger.DeleteResearchSession(cleanup, session, attempt.binding.APIKeyID); err != nil {
					h.log.Warn("research session cleanup unavailable", "session_id", session)
				}
			}
		}()
	}
	forwarding := researchResponse{
		method: in.method, service: in.service, resumeKey: attempt.auth.Headers.Get("Authorization"), requestID: messageID(in.body),
		answerPing: func(reply []byte) error {
			return h.answerResearchPing(r, in.release, in.route, in.service, in.authority, attempt, session, reply)
		},
	}
	initialized = h.copyResearchResponse(w, r, response, forwarding)
}

func researchUserAgent(r *http.Request) string {
	if r != nil && r.Header != nil {
		if ua := strings.TrimSpace(r.Header.Get("User-Agent")); ua != "" && !strings.HasPrefix(strings.ToLower(ua), "go-http-client") {
			return ua
		}
	}
	return code.OpenCodeUserAgent
}

func buildResearchUpstreamRequest(ctx context.Context, r *http.Request, target string, body []byte, authHeaders http.Header, lastEvent, upstreamSession string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, r.Method, target, io.NopCloser(bytes.NewReader(body)))
	if err != nil {
		return nil, code.Refuse(502, "code_connection_invalid")
	}
	request.GetBody, request.Close, request.ContentLength = nil, true, int64(len(body))
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("User-Agent", researchUserAgent(r))
	if r.Method == http.MethodPost {
		request.Header.Set("Content-Type", "application/json")
	}
	if value := r.Header.Get("Mcp-Protocol-Version"); value != "" {
		request.Header.Set("Mcp-Protocol-Version", value)
	}
	if lastEvent != "" {
		request.Header.Set("Last-Event-Id", lastEvent)
	}
	if upstreamSession != "" {
		request.Header.Set("Mcp-Session-Id", upstreamSession)
	}
	maps.Copy(request.Header, authHeaders)
	return request, nil
}

func (h *Handler) applyResearchSessionResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, in researchIngress, attempt *researchAttempt, response *http.Response, upstreamSession string) (string, error) {
	session := in.session
	if response.StatusCode == http.StatusNotFound || r.Method == http.MethodDelete && response.StatusCode >= 200 && response.StatusCode < 300 {
		if session != "" {
			if err := h.ledger.DeleteResearchSession(ctx, session, attempt.binding.APIKeyID); err != nil {
				return "", code.Refuse(503, "code_research_session_unavailable")
			}
		}
	}
	upstreamID := response.Header.Get("Mcp-Session-Id")
	if upstreamID != "" {
		if !validSession(upstreamID) || len(response.Header.Values("Mcp-Session-Id")) != 1 ||
			(in.method != "initialize" && upstreamID != upstreamSession) {
			return "", code.Refuse(502, "code_research_session_invalid")
		}
	}
	if in.method == "initialize" && response.StatusCode == http.StatusOK {
		// An OLP session also fences stateless upstreams: event IDs and stream
		// resumes must not cross caller keys sharing one subscription bearer.
		created, err := h.ledger.CreateResearchSession(ctx, attempt.binding, upstreamID)
		if err != nil {
			return "", err
		}
		session = created
		w.Header().Set("Mcp-Session-Id", session)
	} else if upstreamID != "" && session != "" {
		w.Header().Set("Mcp-Session-Id", session)
	}
	return session, nil
}
