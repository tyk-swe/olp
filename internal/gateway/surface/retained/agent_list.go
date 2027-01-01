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
	x         *kernel.Run
	authority authority.Authority
	endpoint  retained.Endpoint
	size      int
	workers   int
}

type agentListed struct {
	resource *resources.Resource
	pin      *kernel.Pin
	route    *routing.Route
}

type agentScan struct {
	cursor    string
	pending   []*resources.Resource
	lastBatch bool
	exhausted bool
	ready     []agentListed
	overall   time.Duration
}

type agentReservation struct {
	stateReserved bool
	costChecked   bool
	admitted      map[string]bool
}

type agentPage struct {
	items     []json.RawMessage
	delivered []*kernel.PinnedExchange
	last      *resources.Resource
	more      bool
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
	query := r.URL.Query()
	size, refusal := agentPageSize(query.Get("page_size"))
	if refusal != nil {
		fail(refusal)
		return refusal.Status
	}
	l := agentListing{server: s, x: x, authority: a, endpoint: e, size: size}
	scan, err := l.fill(r.Context(), agentScan{cursor: query.Get("page_token"), ready: make([]agentListed, 0, size+1)}, size)
	if err != nil {
		fail(err)
		return err.Status
	}
	ctx, cancel := retainedPageDeadline(r.Context(), len(scan.ready), scan.overall)
	defer cancel()
	page, err := l.read(ctx, scan)
	if err != nil {
		fail(err)
		return err.Status
	}
	response := map[string]any{e.Collection: page.items}
	if page.more && page.last != nil {
		response["next_page_token"] = page.last.ID
	}
	body, err := encodeRetainedPage(response)
	if err != nil {
		fail(err)
		return err.Status
	}
	s.kernel.Settle.WriteStateJSONStatus(w, x, body, http.StatusOK, page.delivered...)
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

func (l agentListing) fill(ctx context.Context, from agentScan, target int) (agentScan, *fault.Error) {
	scan := from
	for len(scan.ready) <= target && !scan.exhausted {
		next, refusal := l.advance(ctx, scan, target)
		if refusal != nil {
			return scan, refusal
		}
		scan = next
	}
	return scan, nil
}

func (l agentListing) advance(ctx context.Context, from agentScan, target int) (agentScan, *fault.Error) {
	scan := from
	if len(scan.pending) == 0 {
		fetchLimit := min(max(target+1-len(scan.ready), 101), 1001)
		rows, err := l.server.store.ListLifecycle(ctx, l.endpoint.Kind, l.x.Caller.KeyID(), fetchLimit, scan.cursor)
		if errors.Is(err, resources.ErrNotFound) {
			return scan, fault.InvalidRequest("invalid_parameter", "The page token is unavailable for this owner.", nil)
		}
		if err != nil {
			return scan, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is unavailable.")
		}
		scan.pending, scan.lastBatch = rows, len(rows) < fetchLimit
		if len(rows) == 0 {
			scan.exhausted = true
			return scan, nil
		}
	}
	resolvedByPos, batchErr := l.server.resolveRetainedRows(ctx, l.x, l.authority, scan.pending, l.endpoint.Operation)
	if batchErr != nil {
		return scan, batchErr
	}
	consumed := 0
	for pos, resource := range scan.pending {
		consumed++
		scan.cursor = resource.ID
		res := resolvedByPos[pos]
		if res == nil {
			continue
		}
		if res.Err != nil {
			if res.Err.Status != http.StatusNotFound && res.Err.Status != http.StatusConflict {
				return scan, res.Err
			}
			continue
		}
		pin, route := res.Pin, res.Route
		if err := l.x.GuardrailSurfaceGate(route); err != nil {
			return scan, err
		}
		if err := l.server.kernel.Retained.RetainedControlPolicy(l.x, pin, route); err != nil {
			return scan, err
		}
		timeout := time.Duration(route.OverallTimeout) * time.Millisecond
		if len(scan.ready) == 0 || timeout < scan.overall {
			scan.overall = timeout
		}
		scan.ready = append(scan.ready, agentListed{resource: resource, pin: pin, route: route})
		if len(scan.ready) > target {
			break
		}
	}
	scan.pending = scan.pending[consumed:]
	scan.exhausted = len(scan.pending) == 0 && scan.lastBatch
	return scan, nil
}

func (l agentListing) reserve(ctx context.Context, resv *agentReservation, ready []agentListed, overall time.Duration) *fault.Error {
	if len(ready) == 0 {
		return nil
	}
	s, x := l.server, l.x
	if !resv.stateReserved {
		if err := s.kernel.Retained.ReserveState(ctx, x, l.authority, overall); err != nil {
			return err
		}
		resv.stateReserved = true
	}
	if resv.admitted == nil {
		resv.admitted = make(map[string]bool)
	}
	authority := x.AdmissionAuthority(l.authority)
	for _, entry := range ready {
		if resv.admitted[entry.route.Slug] {
			continue
		}
		lease, err := s.admission.ReserveRouteRead(ctx, authority.LimitsFor(entry.route.Slug), overall, &resv.costChecked)
		if err != nil {
			return err
		}
		if lease != nil {
			x.Accounting.JoinLease(lease)
		}
		resv.admitted[entry.route.Slug] = true
	}
	return nil
}

func (l agentListing) read(ctx context.Context, from agentScan) (agentPage, *fault.Error) {
	scan := from
	page := agentPage{items: make([]json.RawMessage, 0, l.size)}
	var resv agentReservation
	next, bodySize := 0, 256
	for len(page.items) < l.size && (next < len(scan.ready) || !scan.exhausted) {
		needed := l.size - len(page.items)
		if len(scan.ready)-next <= needed && !scan.exhausted {
			refilled, refusal := l.fill(ctx, scan, next+needed)
			if refusal != nil {
				return page, refusal
			}
			scan = refilled
		}
		batchLen := min(needed, len(scan.ready)-next)
		if batchLen == 0 {
			break
		}
		batch := scan.ready[next : next+batchLen]
		next += batchLen

		if err := l.reserve(ctx, &resv, batch, scan.overall); err != nil {
			return page, err
		}

		results, fetchErr := fanoutRetained(ctx, len(batch), l.workers, func(wctx context.Context, i int) (agentFetchResult, bool, *fault.Error) {
			res := l.fetchItem(wctx, ctx, batch[i])
			return res, res.cancelled, res.err
		})
		for i := range results {
			results[i].exchange.Attach()
		}
		if fetchErr != nil {
			return page, fetchErr
		}

		live := make([]agentFetchResult, 0, len(batch))
		for i := range results {
			res := results[i]
			if res.lost {
				if err := l.server.pinned.ReconcileNotFound(ctx, res.resource.ID, nil, fault.ServerError(503, "provider_state_unavailable", "The deleted resource could not be reconciled.")); err != nil {
					return page, err
				}
				continue
			}
			if res.exchange == nil {
				continue
			}
			live = append(live, res)
		}
		if len(live) == 0 {
			continue
		}

		projInputs := make([]agentProjectionInput, len(live))
		for i, item := range live {
			projInputs[i] = agentProjectionInput{resource: item.resource, rewrite: item.rewrite}
		}
		projected, failedIdx, projectErr := l.server.projectRetainedAgents(ctx, projInputs)
		if projectErr != nil {
			return page, projectionError(live[failedIdx].exchange, projectErr)
		}
		for i, item := range live {
			bodySize += len(projected[i]) + 1
			if bodySize > pinned.RetainedBodyLimit {
				return page, fault.ServerError(502, "provider_protocol_error", "The resource page exceeds the supported response size; request a smaller page.")
			}
			page.items = append(page.items, projected[i])
			page.delivered = append(page.delivered, item.exchange)
			page.last = item.resource
		}
	}
	page.more = next < len(scan.ready) || !scan.exhausted
	return page, nil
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
