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
	workers   int
}

func (l agentListing) workerLimit() int {
	if l.workers > 0 {
		return l.workers
	}
	return retainedListWorkers
}

type agentListed struct {
	resource *resources.Resource
	pin      *kernel.Pin
	route    *routing.Route
}

type agentFetchResult struct {
	resource  *resources.Resource
	rewrite   retained.PreparedRewrite
	exchange  *kernel.PinnedExchange
	lost      bool
	cancelled bool
	err       *fault.Error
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
	eligibleIdx := make([]int, 0, len(rows))
	eligible := make([]*resources.Resource, 0, len(rows))
	for i, resource := range rows {
		if refs.RetainedUnsettled(resource.State) || resource.ContractVersion == nil || *resource.ContractVersion != retained.Revision {
			continue
		}
		eligibleIdx = append(eligibleIdx, i)
		eligible = append(eligible, resource)
	}
	resolved, batchErr := l.server.kernel.Retained.ResolveResources(l.r.Context(), l.x, l.authority, eligible, l.endpoint.Operation, pinned.RetainedRetrieval)
	if batchErr != nil {
		return nil, 0, batchErr
	}
	resolvedByPos := make([]*kernel.ResolvedResource, len(rows))
	for i, pos := range eligibleIdx {
		resolvedByPos[pos] = &resolved[i]
	}
	ready := make([]agentListed, 0, len(eligible))
	var overall time.Duration
	for pos, resource := range rows {
		res := resolvedByPos[pos]
		if res == nil {
			continue
		}
		if res.Err != nil {
			if res.Err.Status != http.StatusNotFound && res.Err.Status != http.StatusConflict {
				return nil, 0, res.Err
			}
			continue
		}
		pin, route := res.Pin, res.Route
		if err := l.x.GuardrailSurfaceGate(route); err != nil {
			return nil, 0, err
		}
		if err := l.server.kernel.Retained.RetainedControlPolicy(l.x, pin, route); err != nil {
			return nil, 0, err
		}
		ready = append(ready, agentListed{resource: resource, pin: pin, route: route})
		timeout := time.Duration(route.OverallTimeout) * time.Millisecond
		if len(ready) == 1 || timeout < overall {
			overall = timeout
		}
	}
	return ready, overall, nil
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
		lease, err := s.admission.ReserveRouteRead(ctx, authority.LimitsFor(entry.route.Slug), overall, &costChecked)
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
	if len(ready) == 0 {
		return items, delivered, nil
	}
	results := make([]agentFetchResult, len(ready))
	poolCtx, cancelPool := context.WithCancel(ctx)
	boundedPool(poolCtx, len(ready), l.workerLimit(), func(wctx context.Context, i int) {
		res := l.fetchItem(wctx, ctx, ready[i])
		results[i] = res
		if res.err != nil {
			cancelPool()
		}
	})
	cancelPool()

	firstErrIdx, firstCancelIdx := -1, -1
	for i := range results {
		if results[i].err != nil {
			if results[i].cancelled {
				if firstCancelIdx == -1 {
					firstCancelIdx = i
				}
			} else if firstErrIdx == -1 {
				firstErrIdx = i
			}
		}
	}
	errIdx := firstErrIdx
	if errIdx == -1 {
		errIdx = firstCancelIdx
	}
	if errIdx >= 0 {
		for i := 0; i <= errIdx; i++ {
			if i < errIdx && results[i].cancelled {
				continue
			}
			results[i].exchange.Attach()
		}
		return nil, nil, results[errIdx].err
	}

	for i := range results {
		results[i].exchange.Attach()
	}

	live := make([]agentFetchResult, 0, len(ready))
	for i := range results {
		res := results[i]
		if res.lost {
			if err := l.server.pinned.ReconcileNotFound(ctx, res.resource.ID, nil, fault.ServerError(503, "provider_state_unavailable", "The deleted resource could not be reconciled.")); err != nil {
				return nil, nil, err
			}
			continue
		}
		if res.exchange == nil {
			continue
		}
		live = append(live, res)
	}
	if len(live) == 0 {
		return items, delivered, nil
	}

	projInputs := make([]agentProjectionInput, len(live))
	for i, item := range live {
		projInputs[i] = agentProjectionInput{resource: item.resource, rewrite: item.rewrite}
	}
	projected, failedIdx, projectErr := l.server.projectRetainedAgents(ctx, projInputs)
	if projectErr != nil {
		return nil, nil, projectionError(live[failedIdx].exchange, projectErr)
	}
	size := 256
	for i, item := range live {
		size += len(projected[i]) + 1
		if size > pinned.RetainedBodyLimit {
			return nil, nil, fault.ServerError(502, "provider_protocol_error", "The resource page exceeds the supported response size; request a smaller page.")
		}
		items = append(items, projected[i])
		delivered = append(delivered, item.exchange)
	}
	return items, delivered, nil
}

func (l agentListing) fetchItem(poolCtx, parentCtx context.Context, entry agentListed) agentFetchResult {
	s, pin := l.server, entry.pin
	if err := s.kernel.Retained.GateRetainedSlot(poolCtx, l.x, pin, entry.route); err != nil {
		return agentFetchResult{resource: entry.resource, cancelled: parentCtx.Err() == nil && poolCtx.Err() != nil, err: err}
	}
	defer s.kernel.Settle.SettlePinnedHold(context.WithoutCancel(parentCtx), pin.Hold)

	endpoint, urlErr := pin.Provider.Connector().ResourceURL(pin.Model, "agents/"+url.PathEscape(entry.resource.UpstreamID), nil)
	if urlErr != nil {
		return agentFetchResult{resource: entry.resource, err: pinned.PinUnavailable()}
	}
	native, exchange, failure := s.kernel.Retained.PinnedDoDetached(poolCtx, l.x, pin, entry.route, nil, http.MethodGet, endpoint, nil, "")
	if failure != nil {
		if failure.Status == http.StatusNotFound {
			return agentFetchResult{resource: entry.resource, exchange: exchange, lost: true}
		}
		return agentFetchResult{
			resource:  entry.resource,
			exchange:  exchange,
			cancelled: parentCtx.Err() == nil && poolCtx.Err() != nil,
			err:       pinned.RetainedPublicError(kernel.UpstreamError(failure), failure.Status),
		}
	}
	rewrite, err := l.prepare(entry.resource, native)
	if err != nil {
		if err.Status == http.StatusBadGateway {
			exchange.InvalidNative()
		}
		return agentFetchResult{resource: entry.resource, exchange: exchange, err: err}
	}
	exchange.CompleteRetainedControl()
	return agentFetchResult{resource: entry.resource, rewrite: rewrite, exchange: exchange}
}

func (l agentListing) prepare(resource *resources.Resource, native *kernel.PinnedResponse) (retained.PreparedRewrite, *fault.Error) {
	invalid := fault.ServerError(502, "provider_protocol_error", "The provider returned an invalid resource.")
	body, readErr := native.ReadBody(l.server.pinned.RetainedResponseLimit())
	_ = native.Body.Close()
	if readErr != nil {
		return retained.PreparedRewrite{}, invalid
	}
	if id, valid := refs.NativeResourceID(body, pinned.RetainedBodyLimit); !valid || id != resource.UpstreamID {
		return retained.PreparedRewrite{}, invalid
	}
	rewrite, referenceErr := prepareRetainedAgent(body)
	if referenceErr != nil {
		return retained.PreparedRewrite{}, invalid
	}
	return rewrite, nil
}
