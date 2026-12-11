package kernel

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (x *Call) Snapshot() *routing.View {
	if x.historicalSnapshot != nil {
		return x.historicalSnapshot
	}
	if x.request.release == nil {
		return nil
	}
	return x.request.release.Snapshot()
}

func (s *Server) prepareContinuation(ctx context.Context, x *Call) *fault.Error {
	c, refusal := s.Refs.PrepareContinuation(ctx, refs.ContinuationRequest{
		Request: x.generation.parsed, Headers: x.semanticHeaders, Query: x.semanticQuery, Authority: &x.authority, Snapshot: x.Snapshot(),
		Authorize: func(ctx context.Context, res *resources.Resource, state *refs.StoredContinuation) *fault.Error {
			return s.AuthorizeContinuation(ctx, x, res, state)
		},
	})
	if refusal != nil || c == nil {
		return refusal
	}
	x.generation.continuation = c
	if c.Parent != nil {
		x.pin = c.Parent
		x.serving = &c.ParentState.Receipt.Serving
		x.servingSlot = c.Parent.SlotID
		x.servingBinding = c.ParentState.Binding
	}
	return nil
}

func (s *Server) AuthorizeContinuation(ctx context.Context, x *Call, res *resources.Resource, state *refs.StoredContinuation) *fault.Error {
	p, _, e := s.ResolveResource(ctx, x, x.authority, res, operationGeneration, RetainedRetrieval)
	if e != nil {
		return e
	}
	return s.authorizeContinuationPin(ctx, x, res, state, p)
}
func (s *Server) authorizeContinuationPin(ctx context.Context, x *Call, res *resources.Resource, state *refs.StoredContinuation, p *Pin) *fault.Error {
	if !p.Provider.Enabled || !p.Slot.Allows(p.Model, res.RouteSlug, x.keyID) {
		return pinned.PinUnavailable()
	}
	if p.Provider.Network != nil && p.Provider.Network.CredentialID != "" {
		if _, err := s.providerNetworkSecret(ctx, x.request.release, &p.Provider); err != nil {
			return pinned.PinUnavailable()
		}
	}
	if p.Model != state.Binding || p.Provider.RevisionID != state.Receipt.Serving.RevisionID || p.Provider.ProfileID != state.Receipt.ProfileID || p.Provider.ProfileRevision != state.Receipt.ProfileRevision {
		return pinned.PinUnavailable()
	}
	return nil
}

// replayContinuation answers a request from the delivery already committed for
// it. That is before admission: the replay makes no attempt and holds no
// reservation, so it has no allowance or metadata to state.
func (s *Server) replayContinuation(w http.ResponseWriter, x *Call) error {
	delivery := x.generation.continuation.Replay
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-OLP-Delivery-Replay", "true")
	w.Header().Set("X-Should-Retry", "false")
	if delivery.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, frame := range delivery.Frames {
			if err := s.WriteContinuationPayload(w, x, interaction.ContinuationFrame(frame)); err != nil {
				return err
			}
		}
		return s.WriteContinuationPayload(w, x, []byte("data: [DONE]\n\n"))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	return s.WriteContinuationPayload(w, x, delivery.Body)
}

// Cached correspondence has the same bounded delivery obligation as its
// original response. It never enters provider dispatch or owns new usage.
func (s *Server) WriteContinuationPayload(w http.ResponseWriter, x *Call, data []byte) error {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = rc.Flush()
	}
	if err != nil {
		return fmt.Errorf("%w: %v", fault.ErrClientWrite, err)
	}
	if len(data) != 0 {
		x.Delivered(s.Now())
	}
	return nil
}

func ContinuationDeliveryOutcome(err error) *Outcome {
	out := &Outcome{Committed: true}
	if err != nil {
		out.Err = (&AttemptFailure{class: ClassCancelled}).Fault()
		out.Cancelled = true
	}
	return out
}
