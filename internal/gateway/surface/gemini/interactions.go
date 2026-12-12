package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

const profile = "gemini-interactions"

type interactionsSurface struct {
	kernel    *kernel.Server
	store     *resources.ContractStore
	resolver  *resources.Resolver
	admission snapshotInstaller
}

func (s interactionsSurface) register(mux *http.ServeMux) {
	mux.HandleFunc("POST /gemini/v1beta/interactions", s.create)
	mux.HandleFunc("GET /gemini/v1beta/interactions/{id}", s.resource)
	mux.HandleFunc("DELETE /gemini/v1beta/interactions/{id}", s.resource)
	mux.HandleFunc("POST /gemini/v1beta/interactions/{id}/cancel", s.resource)
}

type turn struct {
	interactionsSurface
	w         http.ResponseWriter
	r         *http.Request
	x         *kernel.Call
	authority keyauthority.Authority
	end       *turnEnd
}

// turnEnd is the one thing a turn writes after it is built. The deferred
// settlement reads it even when a step panics.
type turnEnd struct {
	pin    *kernel.Pin
	status int
	out    *kernel.Outcome
}

func (s interactionsSurface) begin(w http.ResponseWriter, r *http.Request, stored bool) (turn, bool) {
	x, authority, ok := s.kernel.Entry.Enter(w, r, wire.GeminiInteractions, stored, func(r *http.Request) (keyauthority.Authority, *fault.Error) {
		if _, e := ingress.GeminiClientKey(r, "stream", "last_event_id", "include_input"); e != nil {
			return keyauthority.Authority{}, e
		}
		return s.kernel.Gate.Authenticate(r, "inference")
	})
	if !ok {
		return turn{}, false
	}
	return turn{interactionsSurface: s, w: w, r: r, x: x, authority: authority, end: &turnEnd{status: http.StatusInternalServerError}}, true
}

func (t turn) refuse(e *fault.Error) {
	t.x.Failure, t.end.status = e, e.Status
	if !t.x.ResourceCall() && t.x.Dispatched() && t.x.Strict() && e.Status >= 500 {
		final := *e
		final.NoRetry = true
		fault.WriteSurfaceError(t.w, &final, "gemini")
		return
	}
	fault.WriteSurfaceError(t.w, e, "gemini")
}

func (t turn) supports(provider *routing.Provider, model string) bool {
	return provider.ProfileID == profile && provider.Supports(model, "generation", "gemini", t.x.Mode())
}

func (s interactionsSurface) stateConfigured() bool {
	return s.store != nil && s.store.Encrypted() && s.resolver != nil
}

func (s interactionsSurface) responseLimit() int64 {
	if limit := s.kernel.Config.MaxResponseBytes; limit > 0 {
		return limit
	}
	return 16 << 20
}

func (s interactionsSurface) storeInteraction(ctx context.Context, exchange *kernel.PinnedExchange, p *kernel.Pin, owner, upstreamID, state string, parent *resources.Resource, deferUsage bool) (*resources.Resource, error) {
	x := exchange.Call()
	version := resources.InteractionContract
	expiry := s.kernel.Now().Add(resources.ContinuationLifetime - time.Minute)
	model, _ := json.Marshal(p.Model)
	metadataFields := map[string]json.RawMessage{"upstream_model": model}
	if deferUsage && !s.kernel.Settle.PendingGenerationUsage(x, exchange.Fact(), metadataFields) {
		return nil, errors.New("Interaction generation accounting template unavailable")
	}
	metadata, err := json.Marshal(metadataFields)
	if err != nil {
		return nil, err
	}
	r := &resources.Resource{
		Kind: resources.KindInteraction, APIKeyID: owner, RouteSlug: x.Route.Slug,
		ProviderID: p.Provider.ID, ProviderRevisionID: p.Provider.RevisionID, RouteRevisionID: x.Route.RevisionID,
		TargetID: p.Target.ID, SlotID: p.Slot.ID, CredentialID: p.Slot.CredentialID, State: state, Metadata: metadata,
		ContractVersion: &version, ExpiresAt: &expiry,
	}
	if parent != nil {
		r.ParentID = &parent.UUID
	}
	commitCtx, stopCommit := refs.CommitContext(ctx)
	defer stopCommit()
	stored, err := s.store.PutInteractionContract(commitCtx, r, upstreamID)
	if err == nil && deferUsage {
		if err = kernel.AttachGenerationHTTP(x, stored); err != nil {
			return nil, err
		}
		exchange.DeferGenerationUsage()
	}
	return stored, err
}
