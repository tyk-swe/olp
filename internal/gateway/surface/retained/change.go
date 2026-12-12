package retained

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (q retainedRequest) change() {
	s, end := q.server, q.reply.end
	resource, err := q.addressed()
	if err != nil {
		q.reply.fail(err)
		return
	}
	pin, route, err := q.resolve(resource)
	if err != nil {
		q.reply.fail(err)
		return
	}
	body, err := q.rewriteChange(pin, route, resource)
	if err != nil {
		q.reply.fail(err)
		return
	}
	ctx, cancel := s.kernel.Retained.StateDeadline(q.r.Context(), route)
	defer cancel()
	if err := s.kernel.Retained.AdmitRetainedRequest(ctx, q.x, q.authority, pin, route, q.metersWork()); err != nil {
		q.reply.fail(err)
		return
	}
	endpoint, err := q.upstreamURL(ctx, pin, addressing(q.ancestors, resource.UpstreamID))
	if err != nil {
		q.reply.fail(err)
		return
	}
	mutation, err := s.fenceRetainedMutation(ctx, q.r, q.endpoint, resource, body)
	if err != nil {
		q.reply.fail(err)
		return
	}
	defer s.pinned.SettleFence(ctx, mutation.Close)
	end.status = s.dispatch(q.reply.w, q.r.WithContext(ctx), resourcehttp.RetainedDispatchRequest{
		Call: q.x, Pin: pin, Endpoint: q.endpoint, Resource: resource, Parent: q.parent, URL: endpoint, Body: body, ContentType: q.input.contentType, Lifecycle: mutation, Fail: q.reply.fail,
	})
}

func addressing(ancestors map[string]string, upstreamID string) map[string]string {
	ids := maps.Clone(ancestors)
	ids["id"] = upstreamID
	return ids
}

func (q retainedRequest) addressed() (*resources.Resource, *fault.Error) {
	resource, err := q.owned()
	if err != nil {
		return nil, err
	}
	if resource.ContractVersion == nil || *resource.ContractVersion != retained.Revision {
		return nil, pinned.PinUnavailable()
	}
	return resource, nil
}

func (q retainedRequest) owned() (*resources.Resource, *fault.Error) {
	if q.endpoint.Action == "list" {
		if q.parent == nil {
			return nil, retainedMissing()
		}
		return q.parent, nil
	}
	lifecycle, err := q.server.lifecycle.OpenOwned(q.r.Context(), q.endpoint.Kind, q.x.Caller.KeyID(), q.r.PathValue("id"))
	if err != nil {
		return nil, retainedMissing()
	}
	resource := lifecycle.Resource()
	if q.parent != nil && (resource.ParentID == nil || *resource.ParentID != q.parent.UUID) {
		return nil, retainedMissing()
	}
	return resource, nil
}

func (q retainedRequest) use() pinned.RetainedUse {
	switch e := q.endpoint; {
	case e.Metered && (e.Action == "update" || e.Action == "patch"):
		return pinned.RetainedNewWork
	case e.Action == "delete" || e.Action == "cancel" || e.Action == "list":
		return pinned.RetainedHousekeeping
	}
	return pinned.RetainedRetrieval
}

func (q retainedRequest) resolve(resource *resources.Resource) (*kernel.Pin, *routing.Route, *fault.Error) {
	e := q.endpoint
	pin, route, err := q.server.kernel.Retained.ResolveResource(q.r.Context(), q.x, q.authority, resource, e.Operation, q.use())
	q.reply.end.pin = pin
	if err != nil {
		return nil, nil, err
	}
	q.x.Plan.Leg.Route = route
	if !pin.Provider.Connector().Supports(e.Operation, e.Surface, "unary") {
		return nil, nil, pinned.PinUnavailable()
	}
	if e.Action != "delete" {
		if err := q.x.GuardrailSurfaceGate(route); err != nil {
			return nil, nil, err
		}
	}
	if refs.RetainedUnsettled(resource.State) {
		return nil, nil, fault.ServerError(409, "submission_unknown", "Creation has not been reconciled; this request cannot be resubmitted.")
	}
	return pin, route, nil
}

func (q retainedRequest) rewriteChange(pin *kernel.Pin, route *routing.Route, resource *resources.Resource) ([]byte, *fault.Error) {
	if q.input.source.Root().Kind() != oif.Object {
		return q.input.body, nil
	}
	e := q.endpoint
	inputParent := q.parent
	if e.Kind == "eval" && e.Action == "update" {
		inputParent = resource
	}
	fields, err := retainedInputMetadata(pin, route, q.x.Caller.KeyID(), e, q.input.source, inputParent)
	if err != nil {
		return nil, fault.InvalidRequest("unsupported_parameter", err.Error(), nil)
	}
	if e.Operation == "eval" && e.Action == "update" {
		var metadata map[string]json.RawMessage
		_ = json.Unmarshal(resource.Metadata, &metadata)
		metadata["authorized_models"], _ = json.Marshal(fields.AuthorizedModels)
		metadata["serving_models"], _ = json.Marshal(fields.ServingModels)
		resource.Metadata, _ = json.Marshal(metadata)
	}
	rewritten, err := q.server.rewriteRetainedRequest(q.r.Context(), q.x, q.authority, pin, route, q.input.source, e)
	if err != nil {
		return nil, retainedReferenceUnavailable()
	}
	body, err := retainedCorrelationBody(e, resource, rewritten.Bytes())
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "The resource correlation metadata could not be bound.", nil)
	}
	return body, nil
}

func (s surface) fenceRetainedMutation(ctx context.Context, r *http.Request, e retained.Endpoint, resource *resources.Resource, body []byte) (*resources.Lifecycle, *fault.Error) {
	if !e.Metered || (e.Action != "update" && e.Action != "patch") {
		return nil, nil
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 128 {
		return nil, fault.InvalidRequest("invalid_idempotency_key", "Idempotency-Key of at most 128 bytes is required for a paid mutation.", nil)
	}
	payload := append([]byte(e.Method+":"+e.Pattern+":"+resource.ID+":"+r.URL.RawQuery+":"), body...)
	digest := sha256.Sum256(payload)
	lifecycle, err := s.lifecycle.BeginMutation(ctx, resource, resources.Submission{Operation: e.Operation + ":" + e.Action, Key: key, Digest: digest[:]})
	if err != nil {
		if errors.Is(err, resources.ErrSubmissionConflict) {
			return nil, fault.ServerError(409, "idempotency_conflict", "This mutation identity already exists or conflicts with its original request.")
		}
		return nil, fault.ServerError(503, "provider_state_unavailable", "The paid mutation could not be fenced.")
	}
	return lifecycle, nil
}
