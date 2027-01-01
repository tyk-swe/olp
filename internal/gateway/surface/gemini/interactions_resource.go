package gemini

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type controls struct {
	stream  bool
	resumed bool
	forward url.Values
}

type stored struct {
	id       string
	resource *resources.Resource
	upstream string
	route    *routing.Route
}

func (i stored) parentID() string {
	if i.resource.ParentID == nil {
		return ""
	}
	return resources.LocalID(resources.KindInteraction, *i.resource.ParentID)
}

func (s interactionsSurface) resource(w http.ResponseWriter, r *http.Request) {
	var asked controls
	var interaction stored
	s.runTurn(w, r, true, func(t turn) (*routing.Route, *fault.Error) {
		var e *fault.Error
		if asked, e = t.retrievalControls(); e != nil {
			return nil, e
		}
		if interaction, e = t.storedInteraction(); e != nil {
			return nil, e
		}
		return interaction.route, nil
	}, func(ctx context.Context, t turn, route *routing.Route) *fault.Error {
		if e := s.kernel.Retained.ReserveRetrieval(ctx, t.x, t.authority, route); e != nil {
			return e
		}
		pin, e := t.pinStored(ctx, interaction)
		t.end.pin = pin
		if e != nil {
			return e
		}
		endpoint, e := t.storedURL(pin, interaction, asked)
		if e != nil {
			return e
		}
		response, failure := s.kernel.Retained.PinnedDo(ctx, t.x, pin, r.Method, endpoint, nil, "")
		if r.Method == http.MethodDelete && (failure == nil || failure.Status == http.StatusNotFound) {
			e := t.forget(ctx, response, interaction)
			if e == nil {
				return nil
			}
			if failure == nil {
				return e
			}
		}
		if failure != nil {
			return failure.Fault()
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return unsupportedStatus()
		}
		if asked.stream {
			writer, err := t.relay(ctx, pin, response, binding{store: true, existing: interaction.resource, upstream: interaction.upstream, resumed: asked.resumed})
			t.streamed(writer, err, "The Interaction retrieval stream ended before its terminal contract.")
			return nil
		}
		t.answerStored(ctx, response, interaction)
		return nil
	})
}

func (t turn) retrievalControls() (controls, *fault.Error) {
	if !t.stateConfigured() || !t.authority.Policy.AllowProviderState {
		return controls{}, fault.PermissionError("provider_state_unavailable", "Interaction state is unavailable to this key.")
	}
	query, err := url.ParseQuery(t.r.URL.RawQuery)
	if err != nil {
		return controls{}, fault.InvalidRequest("invalid_request", "The Interaction query is malformed.", nil)
	}
	names := []string{"stream", "last_event_id", "include_input"}
	for _, name := range names {
		if len(query[name]) > 1 {
			return controls{}, fault.InvalidRequest("invalid_request", name+" must not be repeated.", nil)
		}
	}
	if value, found := query["stream"]; found && value[0] != "true" && value[0] != "false" {
		return controls{}, fault.InvalidRequest("invalid_request", "stream must be true or false.", nil)
	}
	stream := query.Get("stream") == "true"
	if stream {
		t.x.Input.SetMode("streaming")
	}
	resumed := len(query["last_event_id"]) > 0
	if t.r.Method != http.MethodGet && (len(query["stream"]) > 0 || resumed || len(query["include_input"]) > 0) || resumed && !stream {
		return controls{}, fault.InvalidRequest("invalid_request", "Interaction retrieval controls are invalid for this method.", nil)
	}
	if values := query["include_input"]; len(values) > 0 && values[0] != "true" && values[0] != "false" {
		return controls{}, fault.InvalidRequest("invalid_request", "include_input must be true or false.", nil)
	}
	if resumed && len(query["last_event_id"][0]) > 512 {
		return controls{}, fault.InvalidRequest("invalid_request", "last_event_id is too long.", nil)
	}
	forward := url.Values{}
	for _, name := range names {
		if values := query[name]; len(values) == 1 {
			forward.Set(name, values[0])
		}
	}
	return controls{stream: stream, resumed: resumed, forward: forward}, nil
}

func (t turn) storedInteraction() (stored, *fault.Error) {
	id := t.r.PathValue("id")
	resource, upstream, err := t.store.ReadInteractionContract(t.r.Context(), t.authority.ID, id)
	if errors.Is(err, resources.ErrNotFound) {
		return stored{}, unknownInteraction()
	}
	if err != nil {
		return stored{}, fault.ServerError(http.StatusConflict, "provider_resource_unavailable", "The Interaction mapping cannot be read.")
	}
	found, ok := t.x.Snapshot().FindRoute(resource.RouteSlug)
	if !ok || !t.authority.Allows("inference", found.Slug, found.ProjectID, t.kernel.Entry.Now()) {
		return stored{}, unknownInteraction()
	}
	route := &found
	t.x.Plan.Leg.Route = route
	if e := t.x.GuardrailSurfaceGate(route); e != nil {
		return stored{}, e
	}
	return stored{id: id, resource: resource, upstream: upstream, route: route}, nil
}

func (t turn) pinStored(ctx context.Context, interaction stored) (*kernel.Pin, *fault.Error) {
	use := pinned.RetainedHousekeeping
	if t.r.Method == http.MethodGet {
		use = pinned.RetainedRetrieval
	}
	pin, retained, e := t.kernel.Retained.ResolveResource(ctx, t.x, t.authority, interaction.resource, "generation", use)
	if e != nil || retained == nil || retained.Slug != interaction.route.Slug || !t.supports(&pin.Provider, pin.Model) {
		return pin, pinned.PinUnavailable()
	}
	return pin, t.kernel.Retained.GatePinnedRetrieval(ctx, t.x, pin)
}

func (t turn) storedURL(pin *kernel.Pin, interaction stored, asked controls) (string, *fault.Error) {
	action := ""
	if t.r.Method == http.MethodPost {
		action = "cancel"
	}
	endpoint, err := pin.Provider.Connector().InteractionsURL(interaction.upstream, action)
	if err != nil {
		return "", pinned.PinUnavailable()
	}
	if t.r.Method != http.MethodGet || len(asked.forward) == 0 {
		return endpoint, nil
	}
	return endpoint + "?" + asked.forward.Encode(), nil
}

func (t turn) forget(ctx context.Context, response *kernel.PinnedResponse, interaction stored) *fault.Error {
	if response != nil {
		defer func() { _ = response.Body.Close() }()
		response.Exchange.Complete(kernel.ClassSuccess)
	}
	commitCtx, stopCommit := refs.CommitContext(ctx)
	err := t.deleteInteraction(commitCtx, t.authority.ID, interaction.id)
	stopCommit()
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The deleted Interaction could not be tombstoned.")
	}
	if response == nil {
		t.kernel.Settle.WriteStateJSON(t.w, t.x, []byte(`{}`))
		return nil
	}
	t.kernel.Settle.WriteStateJSON(t.w, t.x, []byte(`{}`), response.Exchange)
	return nil
}

func (t turn) deleteInteraction(ctx context.Context, owner, localID string) error {
	if t.deleteContract != nil {
		return t.deleteContract(ctx, owner, localID)
	}
	return t.store.DeleteInteractionContract(ctx, owner, localID)
}

func (t turn) answerStored(ctx context.Context, response *kernel.PinnedResponse, interaction stored) {
	const invalid = "The provider returned an invalid or different Interaction."
	result, e := t.readResult(response, invalid)
	if e != nil {
		t.refuse(e)
		return
	}
	if result.ID != interaction.upstream {
		t.refuse(fault.ServerError(http.StatusBadGateway, "provider_protocol_error", invalid))
		return
	}
	// A matching native result belongs to the original generation even when
	// its owner-scoped projection cannot be delivered.
	response.Exchange.Complete(kernel.ClassSuccess)
	commitCtx, stopCommit := refs.CommitContext(ctx)
	err := t.observeInteraction(commitCtx, t.authority.ID, interaction.id, result.Status, result.Source.Root())
	stopCommit()
	if err != nil {
		t.refuse(fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Interaction state could not be updated."))
		return
	}
	projection, e := t.projectStored(interaction, result)
	if e != nil {
		t.refuse(e)
		return
	}
	t.deliver(response, projection, "The Interaction resource could not be delivered.")
}

func (t turn) projectStored(interaction stored, result gemini.InteractionResponse) ([]byte, *fault.Error) {
	safe, e := t.withoutCredentials(result)
	if e != nil {
		return nil, e
	}
	projection, err := safe.WithProjection(interaction.id, interaction.parentID(), interaction.resource.RouteSlug)
	if err != nil {
		return nil, fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider returned an unbound Interaction reference.")
	}
	if containsNativeResourceID(projection, interaction.upstream) {
		return nil, fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider returned an unbound native resource identity.")
	}
	return projection, t.bounded(projection)
}

func unknownInteraction() *fault.Error {
	return fault.NotFoundError("interaction_not_found", "This Interaction does not exist for this key.")
}
