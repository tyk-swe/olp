package research

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type researchResponse struct {
	method, service, resumeKey string
	requestID                  json.RawMessage
	answerPing                 func([]byte) error
}

func researchOriginAllowed(r *http.Request) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	return len(values) == 1 && ingress.SameOrigin(r, values[0])
}

// copyResearchResponse reports whether a valid InitializeResult reached the
// caller. Tentative sessions must be removed when it returns false.
func (h *Handler) copyResearchResponse(w http.ResponseWriter, r *http.Request, response *http.Response, forwarding researchResponse) bool {
	refuse := func() { requestpolicy.WriteError(w, r, code.Refuse(502, "code_research_response_invalid")) }
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		refuse()
		return false
	}
	media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	for _, name := range []string{"Retry-After", "Mcp-Protocol-Version"} {
		if value := response.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if media != "text/event-stream" || response.StatusCode != http.StatusOK {
		return copyResearchUnaryResponse(w, r, response, media, forwarding, refuse)
	}
	return copyResearchStreamResponse(w, r, response, forwarding)
}

func copyResearchUnaryResponse(w http.ResponseWriter, r *http.Request, response *http.Response, media string, forwarding researchResponse, refuse func()) bool {
	raw, err := io.ReadAll(io.LimitReader(response.Body, MaxResponse+1))
	if err != nil || len(raw) > MaxResponse {
		refuse()
		return false
	}
	if response.StatusCode == http.StatusOK && len(raw) != 0 {
		if media != "application/json" {
			refuse()
			return false
		}
		raw, err = Response(raw, forwarding.method, forwarding.service)
		if err != nil || len(raw) == 0 {
			refuse()
			return false
		}
	}
	if media != "" {
		w.Header().Set("Content-Type", media)
	}
	w.WriteHeader(response.StatusCode)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	n, err := w.Write(raw)
	if err != nil || n != len(raw) || response.StatusCode != http.StatusOK || forwarding.method != "initialize" || !Initialized(raw, forwarding.requestID) || r.Context().Err() != nil {
		return false
	}
	// Write may only acknowledge net/http'f local response buffer. Flush the
	// session ID and result before keeping a tentative initialization alive.
	return http.NewResponseController(w).Flush() == nil && r.Context().Err() == nil
}

func copyResearchStreamResponse(w http.ResponseWriter, r *http.Request, response *http.Response, forwarding researchResponse) bool {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(response.StatusCode)
	reader := &io.LimitedReader{R: response.Body, N: MaxResponse + 1}
	decoder := sse.NewDecoder(reader, MaxEvent)
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	if err := controller.Flush(); err != nil {
		return false
	}
	_ = controller.SetWriteDeadline(time.Time{})
	write := func(raw []byte) error {
		_ = controller.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
		defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
		if n, err := w.Write(raw); err != nil {
			return err
		} else if n != len(raw) {
			return io.ErrShortWrite
		}
		return controller.Flush()
	}
	decoder.OnComment = func(line string) error { return write([]byte(line + "\n")) }
	session := r.Header.Get("Mcp-Session-Id")
	if session == "" {
		session = w.Header().Get("Mcp-Session-Id")
	}
	initialized, pings := false, 0
	for {
		frame, err := decoder.NextFrame()
		if err != nil || reader.N <= 0 {
			return initialized
		}
		if !frame.Control && strings.TrimSpace(frame.Data) != "" {
			reply, err := PingResponse([]byte(frame.Data))
			if err != nil {
				return initialized
			}
			if reply != nil {
				// Pings are control traffic within the admitted stream. Bound
				// their count as well as their individual response deadline.
				pings++
				if pings > 32 || forwarding.answerPing == nil || forwarding.answerPing(reply) != nil {
					return initialized
				}
				continue
			}
			filtered, err := Response([]byte(frame.Data), forwarding.method, forwarding.service)
			if err != nil {
				return initialized
			}
			if filtered == nil {
				continue
			}
			frame.Data = string(filtered)
		}
		if frame.ID != nil && *frame.ID != "" {
			sealed, err := SealEventID(session, *frame.ID, forwarding.resumeKey)
			if err != nil {
				return initialized
			}
			frame.ID = &sealed
		}
		if err = write(frame.Encode()); err != nil {
			return initialized
		}
		if forwarding.method == "initialize" && !frame.Control && Initialized([]byte(frame.Data), forwarding.requestID) {
			initialized = true
		}
	}
}

func (h *Handler) client(ctx context.Context, rel *release.Release, cfg routing.Configuration, providerID string) (*http.Client, error) {
	network := cfg.Options.Network
	var secret []byte
	if network != nil && network.CredentialID != "" {
		resolved, err := h.runtime.NetworkSecret(ctx, rel, providerID, network.CredentialID)
		if err != nil {
			return nil, code.Refuse(503, "code_network_credential_unavailable")
		}
		secret = resolved
	}
	client, err := h.egress.RawConnectionClient(network, secret, h.headerTimeout)
	if err != nil {
		return nil, code.Refuse(502, "code_connection_invalid")
	}
	return client, nil
}
