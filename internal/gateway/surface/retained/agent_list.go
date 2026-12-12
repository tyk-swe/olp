package retained

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type agentListing struct {
	server    surface
	r         *http.Request
	x         *kernel.Run
	authority authority.Authority
	endpoint  retained.Endpoint
}

type agentListed struct {
	resource *resources.Resource
	pin      *kernel.Pin
	route    *routing.Route
}

type agentItem struct {
	body     []byte
	exchange *kernel.PinnedExchange
	lost     bool
}

func (s surface) listRetainedLifecycle(w http.ResponseWriter, r *http.Request, x *kernel.Run, a authority.Authority, e retained.Endpoint, fail func(*fault.Error)) int {
	l := agentListing{server: s, r: r, x: x, authority: a, endpoint: e}
	rows, more, err := l.rows()
	if err != nil {
		fail(err)
		return err.Status
	}
	ready, overall, err := l.ready(rows)
	if err != nil {
		fail(err)
		return err.Status
	}
	ctx, cancel := agentPageDeadline(r.Context(), len(ready), overall)
	defer cancel()
	if err := l.reserve(ctx, ready, overall); err != nil {
		fail(err)
		return err.Status
	}
	items, delivered, err := l.read(ctx, ready)
	if err != nil {
		fail(err)
		return err.Status
	}
	response := map[string]any{e.Collection: items}
	if more && len(rows) > 0 {
		response["next_page_token"] = rows[len(rows)-1].ID
	}
	body, err := encodeRetainedPage(response)
	if err != nil {
		fail(err)
		return err.Status
	}
	s.kernel.Settle.WriteStateJSONStatus(w, x, body, http.StatusOK, delivered...)
	return http.StatusOK
}

func agentPageSize(raw string) (int, *fault.Error) {
	if raw == "" {
		return 20, nil
	}
	size, err := strconv.Atoi(raw)
	if err != nil || size < 1 || size > 100 {
		return 0, fault.InvalidRequest("invalid_parameter", "page_size must be between 1 and 100.", nil)
	}
	return size, nil
}

func (l agentListing) rows() ([]*resources.Resource, bool, *fault.Error) {
	query := l.r.URL.Query()
	size, refusal := agentPageSize(query.Get("page_size"))
	if refusal != nil {
		return nil, false, refusal
	}
	rows, err := l.server.store.ListLifecycle(l.r.Context(), l.endpoint.Kind, l.x.Caller.KeyID(), size+1, query.Get("page_token"))
	if errors.Is(err, resources.ErrNotFound) {
		return nil, false, fault.InvalidRequest("invalid_parameter", "The page token is unavailable for this owner.", nil)
	}
	if err != nil {
		return nil, false, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is unavailable.")
	}
	if len(rows) > size {
		return rows[:size], true, nil
	}
	return rows, false, nil
}

func (l agentListing) ready(rows []*resources.Resource) ([]agentListed, time.Duration, *fault.Error) {
	ready := make([]agentListed, 0, len(rows))
	var overall time.Duration
	for _, resource := range rows {
		entry, readable, err := l.resolve(resource)
		if err != nil {
			return nil, 0, err
		}
		if !readable {
			continue
		}
		ready = append(ready, entry)
		timeout := time.Duration(entry.route.OverallTimeout) * time.Millisecond
		if len(ready) == 1 || timeout < overall {
			overall = timeout
		}
	}
	return ready, overall, nil
}

func (l agentListing) resolve(resource *resources.Resource) (agentListed, bool, *fault.Error) {
	if refs.RetainedUnsettled(resource.State) || resource.ContractVersion == nil || *resource.ContractVersion != retained.Revision {
		return agentListed{}, false, nil
	}
	pin, route, err := l.server.kernel.Retained.ResolveResource(l.r.Context(), l.x, l.authority, resource, l.endpoint.Operation, pinned.RetainedRetrieval)
	if err != nil {
		if err.Status != http.StatusNotFound && err.Status != http.StatusConflict {
			return agentListed{}, false, err
		}
		return agentListed{}, false, nil
	}
	if err := l.x.GuardrailSurfaceGate(route); err != nil {
		return agentListed{}, false, err
	}
	if err := l.server.kernel.Retained.RetainedControlPolicy(l.x, pin, route); err != nil {
		return agentListed{}, false, err
	}
	return agentListed{resource: resource, pin: pin, route: route}, true, nil
}

// One deadline covers the page and every lease held for its reads.
func agentPageDeadline(ctx context.Context, reads int, overall time.Duration) (context.Context, context.CancelFunc) {
	if reads == 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, overall)
}

func (l agentListing) reserve(ctx context.Context, ready []agentListed, overall time.Duration) *fault.Error {
	if len(ready) == 0 {
		return nil
	}
	s, x := l.server, l.x
	if err := s.kernel.Retained.ReserveState(ctx, x, l.authority, overall); err != nil {
		return err
	}
	authority := x.AdmissionAuthority(l.authority)
	admitted := make(map[string]bool)
	costChecked := false
	for _, entry := range ready {
		if admitted[entry.route.Slug] {
			continue
		}
		lease, err := s.admission.ReserveRouteLimits(ctx, &authority, entry.route.Slug, quota.ResourceEstimate, overall, quota.CostReservation{}, &costChecked)
		if err != nil {
			return err
		}
		if lease != nil {
			x.Accounting.JoinLease(lease)
		}
		admitted[entry.route.Slug] = true
	}
	return nil
}

func (l agentListing) read(ctx context.Context, ready []agentListed) ([]json.RawMessage, []*kernel.PinnedExchange, *fault.Error) {
	items := make([]json.RawMessage, 0, len(ready))
	var delivered []*kernel.PinnedExchange
	size := 256
	for _, entry := range ready {
		item, err := l.item(ctx, entry)
		if err != nil {
			return nil, nil, err
		}
		if item.lost {
			continue
		}
		size += len(item.body) + 1
		if size > pinned.RetainedBodyLimit {
			return nil, nil, fault.ServerError(502, "provider_protocol_error", "The resource page exceeds the supported response size; request a smaller page.")
		}
		items = append(items, item.body)
		delivered = append(delivered, item.exchange)
	}
	return items, delivered, nil
}

func (l agentListing) item(ctx context.Context, entry agentListed) (agentItem, *fault.Error) {
	s, pin := l.server, entry.pin
	if err := s.kernel.Retained.GateRetainedSlot(ctx, l.x, pin, entry.route); err != nil {
		return agentItem{}, err
	}
	endpoint, urlErr := pin.Provider.Connector().ResourceURL(pin.Model, "agents/"+url.PathEscape(entry.resource.UpstreamID), nil)
	if urlErr != nil {
		s.kernel.Settle.SettlePinnedHold(ctx, pin.Hold)
		return agentItem{}, pinned.PinUnavailable()
	}
	native, failure := s.kernel.Retained.PinnedDo(ctx, l.x, pin, http.MethodGet, endpoint, nil, "")
	if failure != nil {
		s.kernel.Settle.SettlePinnedHold(ctx, pin.Hold)
		return l.unread(ctx, entry.resource, failure)
	}
	body, err := l.accept(ctx, entry.resource, native)
	s.kernel.Settle.SettlePinnedHold(ctx, pin.Hold)
	if err != nil {
		return agentItem{}, err
	}
	return agentItem{body: body, exchange: native.Exchange}, nil
}

func (l agentListing) unread(ctx context.Context, resource *resources.Resource, failure *kernel.AttemptFailure) (agentItem, *fault.Error) {
	if failure.Status != http.StatusNotFound {
		return agentItem{}, pinned.RetainedPublicError(kernel.UpstreamError(failure), failure.Status)
	}
	if err := l.server.pinned.ReconcileNotFound(ctx, resource.ID, nil, fault.ServerError(503, "provider_state_unavailable", "The deleted resource could not be reconciled.")); err != nil {
		return agentItem{}, err
	}
	return agentItem{lost: true}, nil
}

func (l agentListing) accept(ctx context.Context, resource *resources.Resource, native *kernel.PinnedResponse) ([]byte, *fault.Error) {
	invalid := fault.ServerError(502, "provider_protocol_error", "The provider returned an invalid resource.")
	body, readErr := native.ReadBody(l.server.pinned.RetainedResponseLimit())
	_ = native.Body.Close()
	if readErr != nil {
		return nil, invalid
	}
	if id, valid := refs.NativeResourceID(body, pinned.RetainedBodyLimit); !valid || id != resource.UpstreamID {
		return nil, invalid
	}
	rewrite, referenceErr := prepareRetainedAgent(body)
	if referenceErr != nil {
		return nil, invalid
	}
	projected, projectErr := l.server.projectRetainedAgent(ctx, resource, rewrite)
	if projectErr != nil {
		return nil, projectionError(native.Exchange, projectErr)
	}
	native.Exchange.CompleteRetainedControl()
	return projected, nil
}
