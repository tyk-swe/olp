package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	managedbatch "github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

type resourceListSpec struct {
	family      wire.Format
	baseKind    string
	strictKind  string
	noun        string
	preCheckOp  func(*resources.Resource) string
	projectPage func(context.Context, []*resources.Resource, map[string]*refs.DurableDocument) ([]json.RawMessage, error)
}

func (s surface) listResources(w http.ResponseWriter, r *http.Request, spec resourceListSpec) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, spec.family, false)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	limit, after, e := kernel.ListArgs(r)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	kinds := []string{spec.baseKind}
	if authority.Policy.AllowProviderState {
		kinds = append(kinds, spec.strictKind)
	}
	// One extra row reports whether another page follows; it is never
	// authorized or projected.
	rows, err := s.store.ListKinds(r.Context(), kinds, authority.ID, limit+1, after)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, resourceListError(err, "The "+spec.noun+" list could not be read."))
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}

	var strictIDs []string
	var pinRequests []resources.ResolveRequest
	preCheckPinIdx := make(map[int]int)
	strictPinIdx := make(map[int]int)
	for i, row := range rows {
		if spec.preCheckOp != nil {
			if op := spec.preCheckOp(row); op != "" && authority.Policy.AllowProviderState {
				preCheckPinIdx[i] = len(pinRequests)
				pinRequests = append(pinRequests, resources.ResolveRequest{Resource: row, Operation: op})
			}
		}
		if row.Kind == spec.strictKind {
			strictIDs = append(strictIDs, row.ID)
			strictPinIdx[i] = len(pinRequests)
			pinRequests = append(pinRequests, resources.ResolveRequest{Resource: row, Operation: "batch"})
		}
	}

	var durableReads map[string]refs.DurableRead
	var durableBatchErr error
	if len(strictIDs) > 0 {
		durableReads, durableBatchErr = s.kernel.Refs.ReadDurableBatch(r.Context(), spec.strictKind, authority.ID, strictIDs)
	}
	var resolvedPins []resources.ResolveResult
	var pinBatchErr *fault.Error
	if len(pinRequests) > 0 {
		resolvedPins, pinBatchErr = s.kernel.Retained.ResolvePinsBatch(r.Context(), pinRequests)
	}

	contracts := make(map[string]*refs.DurableDocument, len(strictIDs))
	ids := make([]string, 0, len(rows))
	for i, row := range rows {
		if spec.preCheckOp != nil {
			if op := spec.preCheckOp(row); op != "" {
				if !authority.Policy.AllowProviderState {
					s.kernel.Entry.Refuse(x, w, refs.ProviderStateForbidden())
					return
				}
				if pinBatchErr != nil {
					s.kernel.Entry.Refuse(x, w, pinBatchErr)
					return
				}
				if _, _, err := s.kernel.Retained.ResolveResourceWithPin(r.Context(), x, authority, row, resolvedPins[preCheckPinIdx[i]], op, pinned.RetainedHousekeeping); err != nil {
					s.kernel.Entry.Refuse(x, w, err)
					return
				}
			}
		}
		if row.Kind == spec.strictKind {
			unavailable := fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "A "+spec.noun+" in this list is unavailable.")
			if durableBatchErr != nil || pinBatchErr != nil {
				s.kernel.Entry.Refuse(x, w, unavailable)
				return
			}
			read := durableReads[row.ID]
			if read.Err != nil {
				s.kernel.Entry.Refuse(x, w, unavailable)
				return
			}
			if read.Document != nil {
				if _, _, err := s.kernel.Retained.AdmitDurableWithPin(r.Context(), x, authority, row, read.Document, resolvedPins[strictPinIdx[i]], "batch", pinned.RetainedHousekeeping); err != nil {
					s.kernel.Entry.Refuse(x, w, unavailable)
					return
				}
			}
			contracts[row.ID] = read.Document
		}
		ids = append(ids, row.ID)
	}

	items, err := spec.projectPage(r.Context(), rows, contracts)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "A "+spec.noun+" in this list could not be projected."))
		return
	}
	s.kernel.Settle.WriteStateJSON(w, x, listBody(items, ids, hasMore))
}

func (s surface) serveDurableResource(w http.ResponseWriter, r *http.Request, family wire.Format, baseKind, strictKind, noun string, use pinned.RetainedUse, preAdmit func(context.Context, *kernel.Run, keyauthority.Authority, *resources.Resource) (resourcehttp.ResourceTarget, bool, *fault.Error), op func(context.Context, *kernel.Run, keyauthority.Authority, *resources.Resource, *kernel.Pin, *routing.Route) *fault.Error) {
	lookup := pinned.ResourceLookup{
		Kind: refs.DurableKind(baseKind, r.PathValue("id")), ID: r.PathValue("id"),
		Missing: "No " + noun + " with this identifier exists for this key.", Unreadable: "The " + noun + " mapping could not be read.",
	}
	s.pinned.ServeResource(w, r, family, false, s.kernel.Entry.StateBegin, func(ctx context.Context, x *kernel.Run, key keyauthority.Authority) (resourcehttp.ResourceTarget, *fault.Error) {
		if lookup.Kind == strictKind && !key.Policy.AllowProviderState {
			return resourcehttp.ResourceTarget{}, refs.ProviderStateForbidden()
		}
		resource, contract, err := s.kernel.Refs.ReadDurable(ctx, lookup.Kind, key.ID, lookup.ID)
		if err != nil {
			return resourcehttp.ResourceTarget{}, lookup.Fault(err)
		}
		if preAdmit != nil {
			if target, handled, err := preAdmit(ctx, x, key, resource); handled {
				return target, err
			}
		}
		pin, route, failure := s.kernel.Retained.AdmitDurable(ctx, x, key, resource, contract, "batch", use)
		return resourcehttp.ResourceTarget{Resource: resource, Pin: pin, Route: route}, failure
	}, func(ctx context.Context, x *kernel.Run, key keyauthority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		return op(ctx, x, key, target.Resource, target.Pin, target.Route)
	})
}

func (s surface) batchCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op func(context.Context, *kernel.Run, keyauthority.Authority, *resources.Resource, *kernel.Pin, *routing.Route) *fault.Error) {
	s.serveDurableResource(w, r, wire.Batch, resources.KindBatch, resources.KindStrictBatch, "batch", use, nil, op)
}

func (s surface) listBatches(w http.ResponseWriter, r *http.Request) {
	s.listResources(w, r, resourceListSpec{
		family: wire.Batch, baseKind: resources.KindBatch, strictKind: resources.KindStrictBatch,
		noun: "batch", projectPage: s.projectBatchPage,
	})
}

func (s surface) getBatch(w http.ResponseWriter, r *http.Request) {
	s.batchCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
		adapter, e := storedAdapter(res)
		if e != nil {
			return e
		}
		return s.batchRefresh(ctx, w, batchRefreshRequest{
			run: x, resource: res, pin: p, adapter: adapter,
			method: http.MethodGet, path: upstream.JobsPath(adapter, res.UpstreamID, false),
		})
	})
}

func (s surface) cancelBatch(w http.ResponseWriter, r *http.Request) {
	s.batchCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
		adapter, e := storedAdapter(res)
		if e != nil {
			return e
		}
		if adapter == connectors.BatchGeminiManaged {
			if e := s.cancelGeminiManagedBatch(ctx, x, res, p); e != nil {
				return e
			}
			return s.batchRefresh(ctx, w, batchRefreshRequest{
				run: x, resource: res, pin: p, adapter: adapter,
				method: http.MethodGet, path: upstream.JobsPath(adapter, res.UpstreamID, false),
			})
		}
		if res.Kind == resources.KindStrictBatch {
			switch wire.BatchStageOf(res.State) {
			case wire.BatchTerminal:
				return fault.ServerError(http.StatusConflict, "resource_transition", "This batch has already reached a terminal state.")
			case wire.BatchCancelling:
				out, err := s.batchObject(ctx, res)
				if err != nil {
					return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The accepted cancellation could not be projected.")
				}
				s.kernel.Settle.WriteStateJSON(w, x, out)
				return nil
			}
		}
		return s.batchRefresh(ctx, w, batchRefreshRequest{
			run: x, resource: res, pin: p, adapter: adapter,
			method: http.MethodPost, path: upstream.JobsPath(adapter, res.UpstreamID, true), body: []byte(`{}`),
		})
	})
}

func storedAdapter(res *resources.Resource) (connectors.BatchAdapter, *fault.Error) {
	adapter, err := managedbatch.ResourceAdapter(res)
	if err != nil {
		return "", fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The stored provider mapping is malformed.")
	}
	return adapter, nil
}

func (s surface) cancelGeminiManagedBatch(ctx context.Context, x *kernel.Run, res *resources.Resource, p *kernel.Pin) *fault.Error {
	endpoint, err := p.Provider.Connector().ResourceURL(p.Model, upstream.JobsPath(connectors.BatchGeminiManaged, res.UpstreamID, true), nil)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	response, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodPost, endpoint, []byte(`{}`), "application/json")
	if failure != nil {
		return kernel.UpstreamError(failure)
	}
	_ = response.Body.Close()

	response.Exchange.Complete(kernel.ClassSuccess)
	return nil
}

type refreshedBatch struct {
	state    string
	metadata json.RawMessage
}

type batchRefreshRequest struct {
	run      *kernel.Run
	resource *resources.Resource
	pin      *kernel.Pin
	adapter  connectors.BatchAdapter
	method   string
	path     string
	body     []byte
}

func (s surface) batchRefresh(ctx context.Context, w http.ResponseWriter, req batchRefreshRequest) *fault.Error {
	x, res := req.run, req.resource
	result, exchange, e := s.fetchBatch(ctx, x, req.pin, req.method, req.path, req.body)
	if e != nil {
		return e
	}
	refreshed, e := refreshBatchMetadata(res, req.adapter, result, s.kernel.Entry.Config.MaxResponseBytes)
	if e != nil {
		return e
	}
	commitCtx, stopCommit := ctx, func() {}
	if req.method == http.MethodPost {
		commitCtx, stopCommit = refs.CommitContext(ctx)
	}
	defer stopCommit()
	var current *resources.Resource
	if res.Kind == resources.KindStrictBatch {
		if e := s.commitStrictBatchRefresh(ctx, commitCtx, exchange, res, refreshed.state, result); e != nil {
			return e
		}
		current = res
	} else {
		exchange.Complete(kernel.ClassSuccess)
		var err error
		current, err = s.store.RefreshBatch(commitCtx, res.UUID, res.APIKeyID, refreshed.state, refreshed.metadata)
		if err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The refreshed batch state could not be committed.")
		}
	}
	out, err := s.batchObject(ctx, current)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed batch object.")
	}
	s.kernel.Settle.WriteStateJSON(w, x, out, exchange)
	return nil
}

func (s surface) fetchBatch(ctx context.Context, x *kernel.Run, p *kernel.Pin, method, path string, body []byte) ([]byte, *kernel.PinnedExchange, *fault.Error) {
	return s.pinned.ReadPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
		Method: method, Path: path, Body: body, ContentType: "application/json",
		NotFound: func() *fault.Error {
			return fault.NotFoundError("not_found", "No batch with this identifier exists for this key.")
		},
	})
}

func refreshBatchMetadata(res *resources.Resource, adapter connectors.BatchAdapter, result []byte, maxBytes int64) (refreshedBatch, *fault.Error) {
	malformed := fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed batch object.")
	record, err := decodeBatchRecord(res)
	if err != nil {
		return refreshedBatch{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The stored batch mapping is malformed.")
	}
	switch {
	case adapter == connectors.BatchGeminiManaged:
		return refreshGeminiManagedBatch(res, result)
	case adapter.Managed():
		projected, upstreamID, err := upstream.ProjectManagedBatch(adapter, result, cmp.Or(record.CompletionWindow, "24h"))
		if err != nil {
			return refreshedBatch{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned an unknown batch status.")
		}
		if upstreamID != res.UpstreamID {
			return refreshedBatch{}, malformed
		}
		adoption, err := upstream.FilesMetadata(adapter, projected, refs.ResourceModel(res), record.LocalInputFileID, record.Metadata)
		if err != nil {
			return refreshedBatch{}, malformed
		}
		return refreshedBatch{state: adoption.State, metadata: adoption.Metadata}, nil
	default:
		if res.Kind != resources.KindStrictBatch && !retainedIdentityMatches(result, res.UpstreamID, maxBytes) {
			return refreshedBatch{}, malformed
		}
		adoption, err := upstream.FilesMetadata(connectors.BatchOpenAI, result, refs.ResourceModel(res), record.LocalInputFileID, nil)
		if err != nil {
			return refreshedBatch{}, malformed
		}
		return refreshedBatch{state: adoption.State, metadata: adoption.Metadata}, nil
	}
}

func refreshGeminiManagedBatch(res *resources.Resource, result []byte) (refreshedBatch, *fault.Error) {
	batch, err := upstream.DecodeGeminiBatch(result)
	if err != nil || batch.ID != res.UpstreamID {
		return refreshedBatch{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned a mismatched Gemini batch identity.")
	}
	base, err := managedbatch.DecodeGeminiRecord(res.Metadata)
	if err != nil {
		return refreshedBatch{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The stored Gemini batch could not be projected.")
	}
	managed, err := managedbatch.GeminiBatchMetadata(result, refs.ResourceModel(res), base)
	if errors.Is(err, managedbatch.ErrGeminiManagedBatchState) {
		return refreshedBatch{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned an unknown Gemini batch status.")
	}
	if err != nil {
		return refreshedBatch{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned a malformed Gemini batch object.")
	}
	return refreshedBatch{state: managed.Status, metadata: managed.Metadata}, nil
}

func (s surface) commitStrictBatchRefresh(ctx, commitCtx context.Context, exchange *kernel.PinnedExchange, res *resources.Resource, state string, result []byte) *fault.Error {
	validated, _, err := strictBatchResult(result, res.UpstreamID)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned an invalid native batch result.")
	}
	_, contract, err := s.kernel.Refs.ReadDurable(ctx, res.Kind, res.APIKeyID, res.ID)
	if err != nil {
		exchange.Interrupt(kernel.ClassProtocol, true)
		return pinned.DurableError(err)
	}
	if !strictBatchInputMatches(validated, contract.Effective) {
		return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider changed the batch input file identity.")
	}
	exchange.Complete(kernel.ClassSuccess)
	contract.Result = result
	payload, err := json.Marshal(contract)
	if err != nil {
		return pinned.DurableError(err)
	}
	if _, _, err = s.contracts.UpdateDurableContract(commitCtx, res.Kind, res.APIKeyID, res.ID, state, payload); err != nil {
		return pinned.DurableError(err)
	}
	return nil
}

func vendorBatchRefusal(x *kernel.Run, route *routing.Route) *fault.Error {
	if x == nil || route == nil {
		return nil
	}
	for _, target := range route.Targets {
		provider, ok := x.Snapshot().FindProvider(target.ProviderID)
		if !ok {
			continue
		}
		if reason, refused := vendors.BatchRefusalFor(provider.VendorID); refused {
			return fault.PolicyUnavailable("target_capability", reason)
		}
	}
	return nil
}

func strictBatchTargetRefusal(p *kernel.Pin) *fault.Error {
	if p != nil && !p.Provider.Connector().NativeOpenAI() {
		return fault.PolicyUnavailable("target_capability",
			"Strict routes serve files and batches only for OpenAI and Azure.")
	}
	return nil
}
