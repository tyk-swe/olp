package research

import (
	"bytes"
	"context"
	"io"
	"maps"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
)

// answerResearchPing answers only a validated upstream liveness request, under
// the stream's existing admission. Reauthorization fences revocations and
// generation changes without reserving another concurrency slot for the stream.
func (h *Handler) answerResearchPing(r *http.Request, release *release.Release, route code.Route, service string, authority keyauthority.Authority, attempt *researchAttempt, session string, reply []byte) error {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	fresh, account, err := h.researchAuthority(r.WithContext(ctx), route, service, authority)
	if err != nil {
		return err
	}
	auth, err := h.researchAuthorization(ctx, attempt.config, account, service)
	if err != nil {
		return err
	}
	if researchBinding(fresh.ID, route, service, account, auth) != attempt.binding {
		return code.Refuse(409, "code_research_session_invalid")
	}
	upstream, err := h.ledger.ResearchSession(ctx, session, attempt.binding)
	if err != nil {
		return err
	}
	// A separate raw connection avoids waiting behind the SSE connection when
	// the provider'f per-client connection limit is one. This POST is never replayed.
	client, err := h.client(ctx, release, attempt.config, account.ProviderID)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	request, err := buildResearchPingRequest(ctx, r, code.ResearchEndpoint(service), reply, auth.Headers, upstream)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return code.Refuse(502, "code_research_upstream_unavailable")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted && response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusOK {
		return code.Refuse(502, "code_research_ping_refused")
	}
	return nil
}

func buildResearchPingRequest(ctx context.Context, r *http.Request, target string, reply []byte, authHeaders http.Header, upstreamSession string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, io.NopCloser(bytes.NewReader(reply)))
	if err != nil {
		return nil, err
	}
	request.ContentLength, request.Close, request.GetBody = int64(len(reply)), true, nil
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("User-Agent", researchUserAgent(r))
	if upstreamSession != "" {
		request.Header.Set("Mcp-Session-Id", upstreamSession)
	}
	if r != nil && r.Header != nil {
		if protocol := r.Header.Get("Mcp-Protocol-Version"); protocol != "" {
			request.Header.Set("Mcp-Protocol-Version", protocol)
		}
	}
	maps.Copy(request.Header, authHeaders)
	return request, nil
}
