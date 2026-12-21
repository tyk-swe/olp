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

func (x *Run) Snapshot() *routing.View {
	if x.Plan.historicalSnapshot != nil {
		return x.Plan.historicalSnapshot
	}
	if x.Identity.release == nil {
		return nil
	}
	return x.Identity.release.Snapshot()
}

func (s *Inference) prepareContinuation(ctx context.Context, x *Run) *fault.Error {
	c, refusal := s.Refs.PrepareContinuation(ctx, refs.ContinuationRequest{
		Request: x.model.generation.parsed, Headers: x.Input.semantics.semanticHeaders, Query: x.Input.semantics.semanticQuery, Authority: &x.Caller.authority, Snapshot: x.Snapshot(),
	}, func(ctx context.Context, res *resources.Resource, state *refs.StoredContinuation) *fault.Error {
		return s.AuthorizeContinuation(ctx, x, res, state)
	})
	if refusal != nil || c == nil {
		return refusal
	}
	x.model.generation.continuation = c
	if c.Parent != nil {
		x.Bindings.pin = c.Parent
		x.Bindings.serving = &c.ParentState.Receipt.Serving
		x.Bindings.servingSlot = c.Parent.SlotID
		x.Bindings.servingBinding = c.ParentState.Binding
	}
	return nil
}

func (s *Inference) AuthorizeContinuation(ctx context.Context, x *Run, res *resources.Resource, state *refs.StoredContinuation) *fault.Error {
	p, _, e := s.core.retained.ResolveResource(ctx, x, x.Caller.authority, res, operationGeneration, pinned.RetainedRetrieval)
	if e != nil {
		return e
	}
	return s.authorizeContinuationPin(ctx, x, res, state, p)
}
func (s *Inference) authorizeContinuationPin(ctx context.Context, x *Run, res *resources.Resource, state *refs.StoredContinuation, p *Pin) *fault.Error {
	return s.core.retained.pinAccess(x, &x.Caller.authority).CheckContract(ctx, &p.Binding, res.RouteSlug, state.Binding, state.Receipt)
}

// replayContinuation answers a request from the delivery already committed for
// it. That is before admission: the replay makes no attempt and holds no
// reservation, so it has no allowance or metadata to state.
func (s *Inference) replayContinuation(w http.ResponseWriter, x *Run) error {
	delivery := x.model.generation.continuation.Replay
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
func (s *Inference) WriteContinuationPayload(w http.ResponseWriter, x *Run, data []byte) error {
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
