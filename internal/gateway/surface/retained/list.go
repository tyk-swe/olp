package retained

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
)

const retainedListWorkers = 12

func boundedPool(ctx context.Context, total, workers int, fn func(context.Context, int)) {
	if total <= 0 {
		return
	}
	if workers <= 0 {
		workers = retainedListWorkers
	}
	if workers > total {
		workers = total
	}
	if workers == 1 {
		for i := range total {
			if ctx.Err() != nil {
				return
			}
			fn(ctx, i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= total {
					return
				}
				fn(ctx, idx)
			}
		}()
	}
	wg.Wait()
}

func retainedWorkerLimit(workers int) int {
	if workers > 0 {
		return workers
	}
	return retainedListWorkers
}

func fanoutRetained[T any](ctx context.Context, total, workers int, fn func(context.Context, int) (T, bool, *fault.Error)) ([]T, *fault.Error) {
	results := make([]T, total)
	if total <= 0 {
		return results, nil
	}
	errs := make([]*fault.Error, total)
	cancelled := make([]bool, total)
	poolCtx, cancelPool := context.WithCancel(ctx)
	defer cancelPool()
	boundedPool(poolCtx, total, retainedWorkerLimit(workers), func(wctx context.Context, i int) {
		res, wasCancelled, err := fn(wctx, i)
		results[i] = res
		errs[i] = err
		cancelled[i] = wasCancelled
		if err != nil {
			cancelPool()
		}
	})

	var firstErr, firstCancel *fault.Error
	for i, err := range errs {
		if err == nil {
			continue
		}
		if cancelled[i] {
			if firstCancel == nil {
				firstCancel = err
			}
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return results, firstErr
	}
	return results, firstCancel
}

type retainedListQuery struct {
	limit     int
	cursor    string
	ascending bool
	beta      bool
	route     string
}

type retainedListing struct {
	server    surface
	x         *kernel.Run
	authority authority.Authority
	endpoint  retained.Endpoint
	query     retainedListQuery
	workers   int
}

type retainedScan struct {
	cursor    string
	pending   []*resources.Resource
	lastBatch bool
	exhausted bool
	ready     []kernel.RetainedListEntry
	overall   time.Duration
}

type retainedPage struct {
	items     []json.RawMessage
	delivered []*kernel.PinnedExchange
	last      *resources.Resource
	more      bool
}

func (s surface) listRetainedGeneric(w http.ResponseWriter, r *http.Request, x *kernel.Run, a authority.Authority, e retained.Endpoint, fail func(*fault.Error)) int {
	query, refusal := readRetainedListQuery(r, e)
	if refusal != nil {
		fail(refusal)
		return refusal.Status
	}
	l := retainedListing{server: s, x: x, authority: a, endpoint: e, query: query}
	scan, refusal := l.fill(r.Context(), retainedScan{cursor: query.cursor, ready: make([]kernel.RetainedListEntry, 0, query.limit+1)}, query.limit)
	if refusal != nil {
		fail(refusal)
		return refusal.Status
	}
	ctx, cancel := retainedPageDeadline(r.Context(), len(scan.ready), scan.overall)
	ledger, gateErr := s.kernel.Retained.ReserveRetainedPage(ctx, x, a, scan.ready, query.limit, scan.overall)
	defer cancel()
	defer ledger.Settle(ctx)
	if gateErr != nil {
		fail(gateErr)
		return gateErr.Status
	}
	page, refusal := l.collect(ctx, ledger, scan)
	if refusal != nil {
		fail(refusal)
		return refusal.Status
	}
	body, encodeErr := encodeRetainedPage(page.document(e))
	if encodeErr != nil {
		fail(encodeErr)
		return encodeErr.Status
	}
	s.kernel.Settle.WriteStateJSONStatus(w, x, body, http.StatusOK, page.delivered...)
	return http.StatusOK
}

func retainedListParameters(e retained.Endpoint) (size, cursor string) {
	switch {
	case e.Surface == "gemini" || e.Surface == "native":
		return "pageSize", "pageToken"
	case e.Surface == "anthropic" && e.Operation == "skill":
		return "limit", "page"
	case e.Surface == "anthropic":
		return "limit", "after_id"
	}
	return "limit", "after"
}

func unsupportedRetainedListQueryParam(name string) *fault.Error {
	return fault.InvalidRequest("invalid_parameter", "Unsupported query parameter: "+name+".", &name)
}

func readRetainedListQuery(r *http.Request, e retained.Endpoint) (retainedListQuery, *fault.Error) {
	sizeParam, cursorParam := retainedListParameters(e)
	asked := r.URL.Query()
	for _, name := range slices.Sorted(maps.Keys(asked)) {
		if name == sizeParam || name == cursorParam || name == "order" || (e.Surface == "gemini" && name == "key") || (e.Surface == "anthropic" && e.Operation == "skill" && name == "beta") {
			continue
		}
		return retainedListQuery{}, unsupportedRetainedListQueryParam(name)
	}
	order := asked.Get("order")
	if order != "" && order != "asc" && order != "desc" {
		return retainedListQuery{}, fault.InvalidRequest("invalid_parameter", "order must be asc or desc.", nil)
	}
	limit, refusal := retainedPageSize(asked.Get(sizeParam))
	if refusal != nil {
		return retainedListQuery{}, refusal
	}
	beta := false
	if values, ok := asked["beta"]; ok {
		if len(values) == 0 {
			param := "beta"
			return retainedListQuery{}, fault.InvalidRequest("invalid_parameter", "beta must be true.", &param)
		}
		for _, v := range values {
			if v != "true" {
				param := "beta"
				return retainedListQuery{}, fault.InvalidRequest("invalid_parameter", "beta must be true.", &param)
			}
		}
		beta = true
	}
	cursor := asked.Get(cursorParam)
	return retainedListQuery{limit: limit, cursor: cursor, ascending: order == "asc", beta: beta, route: strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader))}, nil
}

func retainedPageSize(raw string) (int, *fault.Error) {
	if raw == "" {
		return 20, nil
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 1 || parsed > 1000 {
		return 0, fault.InvalidRequest("invalid_parameter", "Page size must be between 1 and 1000.", nil)
	}
	return parsed, nil
}

// One deadline covers the page and every lease held for its reads.
func retainedPageDeadline(ctx context.Context, reads int, overall time.Duration) (context.Context, context.CancelFunc) {
	if reads <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, overall)
}

func (s surface) resolveRetainedRows(ctx context.Context, x *kernel.Run, a authority.Authority, rows []*resources.Resource, operation string) ([]*kernel.ResolvedResource, *fault.Error) {
	eligibleIdx := make([]int, 0, len(rows))
	eligible := make([]*resources.Resource, 0, len(rows))
	for i, resource := range rows {
		if refs.RetainedUnsettled(resource.State) || resource.ContractVersion == nil || *resource.ContractVersion != retained.Revision {
			continue
		}
		eligibleIdx = append(eligibleIdx, i)
		eligible = append(eligible, resource)
	}
	resolved, batchErr := s.kernel.Retained.ResolveResources(ctx, x, a, eligible, operation, pinned.RetainedRetrieval)
	if batchErr != nil {
		return nil, batchErr
	}
	resolvedByPos := make([]*kernel.ResolvedResource, len(rows))
	for i, pos := range eligibleIdx {
		resolvedByPos[pos] = &resolved[i]
	}
	return resolvedByPos, nil
}

// fill reads the owner's rows until the scan holds more than target readable
// entries or the rows run out. Each entry is policy-checked as it is collected,
// so entries added by a refill carry the same prices and guardrails.
func (l retainedListing) fill(ctx context.Context, from retainedScan, target int) (retainedScan, *fault.Error) {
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

type retainedFetchResult struct {
	entry       kernel.RetainedListEntry
	cost        quota.Bounds
	source      oif.Document
	observation resources.RetainedObservation
	rewrite     retained.PreparedRewrite
	exchange    *kernel.PinnedExchange
	gone        bool
	cancelled   bool
	err         *fault.Error
}

func (l retainedListing) advance(ctx context.Context, from retainedScan, target int) (retainedScan, *fault.Error) {
	scan := from
	if len(scan.pending) == 0 {
		fetchLimit := min(max(target+1-len(scan.ready), 101), 1001)
		rows, err := l.server.store.ListLifecycleOrdered(ctx, l.endpoint.Kind, l.x.Caller.KeyID(), fetchLimit, scan.cursor, l.query.ascending, l.query.route)
		if errors.Is(err, resources.ErrNotFound) {
			return scan, fault.InvalidRequest("invalid_parameter", "The page token is unavailable for this owner.", nil)
		}
		if err != nil {
			return scan, fault.ServerError(503, "provider_state_unavailable", "Provider state is unavailable.")
		}
		scan.pending, scan.lastBatch = rows, len(rows) < fetchLimit
		if len(rows) == 0 {
			scan.exhausted = true
			return scan, nil
		}
	}
	resolvedByPos, resolveBatchErr := l.server.resolveRetainedRows(ctx, l.x, l.authority, scan.pending, l.endpoint.Operation)
	if resolveBatchErr != nil {
		return scan, resolveBatchErr
	}
	consumed := 0
	for pos, resource := range scan.pending {
		consumed++
		scan.cursor = resource.ID
		res := resolvedByPos[pos]
		if res == nil {
			continue
		}
		entry, readable, refusal := l.candidateFromResolved(resource, *res)
		if refusal != nil {
			return scan, refusal
		}
		if !readable {
			continue
		}
		timeout := time.Duration(entry.Route.OverallTimeout) * time.Millisecond
		if len(scan.ready) == 0 || timeout < scan.overall {
			scan.overall = timeout
		}
		scan.ready = append(scan.ready, entry)
		if len(scan.ready) > target {
			break
		}
	}
	scan.pending = scan.pending[consumed:]
	scan.exhausted = len(scan.pending) == 0 && scan.lastBatch
	return scan, nil
}

func (l retainedListing) candidateFromResolved(resource *resources.Resource, res kernel.ResolvedResource) (kernel.RetainedListEntry, bool, *fault.Error) {
	s, x := l.server, l.x
	if res.Err != nil {
		if res.Err.Status != http.StatusNotFound && res.Err.Status != http.StatusConflict {
			return kernel.RetainedListEntry{}, false, res.Err
		}
		return kernel.RetainedListEntry{}, false, nil
	}
	p, route := res.Pin, res.Route
	x.Plan.Leg.Route = route
	if gateErr := x.GuardrailSurfaceGate(route); gateErr != nil {
		return kernel.RetainedListEntry{}, false, gateErr
	}
	admission, policyErr := s.kernel.Retained.PrepareRetainedAdmission(x, p, false)
	if policyErr != nil {
		return kernel.RetainedListEntry{}, false, policyErr
	}
	return kernel.RetainedListEntry{Resource: resource, Pin: p, Route: route, Admission: admission}, true, nil
}

// collect reads entries until the page is full, refilling the scan after a
// provider lost a resource so a page never returns empty with a continuation
// while live resources remain.
func (l retainedListing) collect(ctx context.Context, ledger *kernel.RetainedPage, from retainedScan) (retainedPage, *fault.Error) {
	scan, page, next, size := from, retainedPage{items: make([]json.RawMessage, 0, l.query.limit)}, 0, 256
	object := retained.Endpoint{Family: l.endpoint.Family, Action: "get"}
	for len(page.items) < l.query.limit && (next < len(scan.ready) || !scan.exhausted) {
		needed := l.query.limit - len(page.items)
		if len(scan.ready)-next < needed && !scan.exhausted {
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

		results, fetchErr := fanoutRetained(ctx, len(batch), l.workers, func(wctx context.Context, i int) (retainedFetchResult, bool, *fault.Error) {
			res := l.fetchItem(wctx, ctx, ledger, batch[i], scan.overall)
			return res, res.cancelled, res.err
		})
		// A failed page delivers no items, but successful sibling requests
		// still count toward route spend and every attempt needs a record.
		live := make([]retainedFetchResult, 0, len(batch))
		for _, res := range results {
			res.exchange.Attach()
			if res.exchange == nil || res.err != nil || res.gone {
				continue
			}
			ledger.Answered(res.entry.Route.Slug, res.exchange.Fact)
			ledger.Spent(res.entry.Route.Slug, res.cost)
			live = append(live, res)
		}
		if fetchErr != nil {
			// Persist verified usage from completed reads even when another
			// provider failed and the page cannot be delivered.
			if refusal := l.commitBatch(ctx, live); refusal != nil {
				return page, refusal
			}
			return page, fetchErr
		}
		for _, res := range results {
			if res.gone {
				if err := l.forget(ctx, res.entry.Resource); err != nil {
					return page, err
				}
			}
		}
		if len(live) == 0 {
			continue
		}

		projInputs := make([]genericProjectionInput, len(live))
		for i, item := range live {
			projInputs[i] = genericProjectionInput{resource: item.entry.Resource, source: item.source, rewrite: item.rewrite}
		}
		projected, failedIdx, projectErr := l.server.projectGenerics(ctx, object, projInputs)
		if projectErr != nil {
			return page, projectionError(live[failedIdx].exchange, projectErr)
		}
		for i := range live {
			size += len(projected[i]) + 1
			if size > pinned.RetainedBodyLimit {
				return page, fault.ServerError(502, "provider_protocol_error", "The resource page exceeds the supported response size; request a smaller page.")
			}
		}
		if refusal := l.commitBatch(ctx, live); refusal != nil {
			return page, refusal
		}
		for i, item := range live {
			page.items = append(page.items, projected[i])
			page.delivered = append(page.delivered, item.exchange)
			page.last = item.entry.Resource
		}
	}
	page.more = next < len(scan.ready) || !scan.exhausted
	return page, nil
}

// fetchItem admits one entry, fetches it from its provider, and prepares its
// rewrite and observation metadata. It always settles any acquired slot hold.
func (l retainedListing) fetchItem(waveCtx, parentCtx context.Context, ledger *kernel.RetainedPage, entry kernel.RetainedListEntry, overall time.Duration) retainedFetchResult {
	s, resource, p := l.server, entry.Resource, entry.Pin
	cost, refusal := ledger.Admit(waveCtx, entry, overall)
	if refusal != nil {
		return retainedFetchResult{entry: entry, cancelled: parentCtx.Err() == nil && waveCtx.Err() != nil, err: refusal}
	}
	defer s.kernel.Settle.SettlePinnedHold(context.WithoutCancel(parentCtx), p.Hold)

	native, exchange, gone, refusal := l.ask(waveCtx, entry)
	if refusal != nil {
		return retainedFetchResult{entry: entry, exchange: exchange, cancelled: parentCtx.Err() == nil && waveCtx.Err() != nil, err: refusal}
	}
	if gone {
		return retainedFetchResult{entry: entry, exchange: exchange, gone: true}
	}
	source, observation, rewrite, refusal := l.parseAndPrepare(resource, native)
	if refusal != nil {
		if refusal.Status == http.StatusBadGateway {
			exchange.InvalidNative()
		}
		return retainedFetchResult{entry: entry, exchange: exchange, err: refusal}
	}
	_ = pinned.ObserveRetainedUsage(exchange, source, false)
	exchange.Complete(kernel.ClassSuccess)
	return retainedFetchResult{
		entry:       entry,
		cost:        cost,
		source:      source,
		observation: observation,
		rewrite:     rewrite,
		exchange:    exchange,
	}
}

func retainedObjectURL(e retained.Endpoint, p *kernel.Pin, upstreamID string, query retainedListQuery) (string, error) {
	object := retained.Endpoint{Family: e.Family, Action: "get", Method: "GET", Pattern: e.Path + "/{id}"}
	var params url.Values
	if query.beta {
		params = url.Values{"beta": {"true"}}
	}
	return p.Provider.Connector().ResourceURL(p.Model, retainedUpstreamPath(object, map[string]string{"id": upstreamID}), params)
}

func (l retainedListing) ask(ctx context.Context, entry kernel.RetainedListEntry) (*kernel.PinnedResponse, *kernel.PinnedExchange, bool, *fault.Error) {
	endpoint, urlErr := retainedObjectURL(l.endpoint, entry.Pin, entry.Resource.UpstreamID, l.query)
	if urlErr != nil {
		return nil, nil, false, pinned.PinUnavailable()
	}
	admission := entry.Admission
	native, exchange, callErr := l.server.kernel.Retained.PinnedDoDetached(ctx, l.x, entry.Pin, entry.Route, &admission, http.MethodGet, endpoint, nil, "")
	if callErr == nil {
		return native, exchange, false, nil
	}
	if callErr.Status == http.StatusNotFound {
		return nil, exchange, true, nil
	}
	return nil, exchange, false, pinned.RetainedPublicError(kernel.UpstreamError(callErr), callErr.Status)
}

func (l retainedListing) forget(ctx context.Context, resource *resources.Resource) *fault.Error {
	return l.server.pinned.ReconcileNotFound(ctx, resource.ID, nil, fault.ServerError(503, "provider_state_unavailable", "The deleted resource could not be reconciled."))
}

func (l retainedListing) parseAndPrepare(resource *resources.Resource, native *kernel.PinnedResponse) (oif.Document, resources.RetainedObservation, retained.PreparedRewrite, *fault.Error) {
	s, e := l.server, l.endpoint
	invalid := fault.ServerError(502, "provider_protocol_error", "The provider returned an invalid resource.")
	uncommitted := fault.ServerError(503, "provider_state_unavailable", "Resource billing metadata could not be committed.")
	body, readErr := native.ReadBody(s.pinned.RetainedResponseLimit())
	_ = native.Body.Close()
	if readErr != nil || !retainedNames(e, body, resource.UpstreamID) {
		return oif.Document{}, resources.RetainedObservation{}, retained.PreparedRewrite{}, invalid
	}
	object := retained.Endpoint{Family: e.Family, Action: "get"}
	source, parseErr := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
	if parseErr != nil {
		return oif.Document{}, resources.RetainedObservation{}, retained.PreparedRewrite{}, invalid
	}
	if err := resources.EnrichRetained(resource, object, source, s.kernel.Entry.Now()); err != nil {
		return oif.Document{}, resources.RetainedObservation{}, retained.PreparedRewrite{}, uncommitted
	}
	observation, observeErr := resources.ObserveRetained(resource, object, source, s.kernel.Entry.Now())
	if observeErr != nil {
		return oif.Document{}, resources.RetainedObservation{}, retained.PreparedRewrite{}, uncommitted
	}
	rewrite, referenceErr := retained.PrepareRewrite(source, responseRefs(object, source))
	if referenceErr != nil {
		return oif.Document{}, resources.RetainedObservation{}, retained.PreparedRewrite{}, invalid
	}
	return source, observation, rewrite, nil
}

func retainedNames(e retained.Endpoint, body []byte, upstreamID string) bool {
	object := e
	object.Action = "get"
	ids, err := createIDs(object, body)
	return err == nil && len(ids) == 1 && ids[0] == upstreamID
}

func (l retainedListing) commitBatch(ctx context.Context, items []retainedFetchResult) *fault.Error {
	if len(items) == 0 {
		return nil
	}
	s := l.server
	commitCtx, commitCancel := refs.CommitContext(ctx)
	defer commitCancel()
	toSave := make([]*resources.Resource, len(items))
	for i, item := range items {
		toSave[i] = item.entry.Resource
	}
	if err := s.retained.SaveRetainedResults(commitCtx, toSave); err != nil {
		return fault.ServerError(503, "provider_state_unavailable", "Resource billing metadata could not be committed.")
	}
	if l.endpoint.Operation == "fine_tuning" {
		for _, item := range items {
			if err := s.retained.DiscoverRetainedModels(commitCtx, item.entry.Resource, item.source); err != nil {
				return fault.ServerError(503, "provider_state_unavailable", "Resource billing metadata could not be committed.")
			}
		}
	}
	for _, item := range items {
		if err := s.retained.RecordRetainedObservation(commitCtx, item.entry.Resource, item.observation, nil); err != nil {
			return fault.ServerError(503, "provider_state_unavailable", "Resource billing metadata could not be committed.")
		}
	}
	return nil
}

func (p retainedPage) document(e retained.Endpoint) map[string]any {
	response := map[string]any{e.Collection: p.items}
	continues := p.more && p.last != nil
	if continues && (e.Surface == "gemini" || e.Surface == "native") {
		response["nextPageToken"] = p.last.ID
	}
	if e.Operation == "skill" {
		// The Skills auto-pager follows next_page, not has_more.
		response["next_page"] = nil
		if continues {
			response["next_page"] = p.last.ID
		}
	}
	if e.Surface != "openai" && e.Surface != "anthropic" {
		return response
	}
	response["has_more"] = p.more
	if e.Surface == "openai" {
		response["object"] = "list"
	}
	if len(p.items) > 0 {
		response["first_id"] = retainedItemIdentity(p.items[0], e.Identity)
		response["last_id"] = retainedItemIdentity(p.items[len(p.items)-1], e.Identity)
	}
	return response
}

func retainedItemIdentity(item json.RawMessage, field string) string {
	parsed, _ := oif.ParseJSON(item, oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
	identity, _ := parsed.Root().Lookup(field)
	text, _ := identity.Text()
	return text
}
