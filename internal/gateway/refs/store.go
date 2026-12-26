package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

var errResponseModel = errors.New("the provider reused a response identifier for another model")

type ResponseSpec struct {
	Identity      resources.NativeIdentity
	Model         string
	TargetPattern string
	Previous      *resources.Resource
	Receipt       *oif.Receipt
	Pending       func(*events.AttemptFact) (*events.Deferred, json.RawMessage, error)
}

type Response struct {
	service             *Service
	spec                ResponseSpec
	requestedModel      string
	upstreamID, localID string
	deferred            *events.Deferred
	streamUsage         openai.ResponseStreamUsage
	bindFn              func(context.Context, string, string, oif.Value, *events.AttemptFact) error
}

func (s *Service) Response(request *wire.Request, spec ResponseSpec) *Response {
	if s.store == nil || !StoreRequested(request) {
		return nil
	}
	return &Response{service: s, spec: spec, requestedModel: request.Route}
}

func (r *Response) strict() bool { return r.spec.Identity.Kind == resources.KindStrictResponse }

func (r *Response) Deferred() *events.Deferred {
	if r == nil {
		return nil
	}
	return r.deferred
}

func responseID(value oif.Value) (string, bool) {
	id, present := value.Lookup("id")
	upstream, valid := id.Text()
	if !present || !valid || upstream == "" || len(upstream) > 512 || strings.HasPrefix(upstream, resources.KindResponse+"_") || strings.HasPrefix(upstream, resources.KindStrictResponse+"_") {
		return "", false
	}
	return upstream, true
}

func (r *Response) projection() ResponseProjection {
	projection := ResponseProjection{UpstreamID: r.upstreamID, LocalID: r.localID, Route: cmp.Or(r.requestedModel, r.spec.Identity.RouteSlug)}
	if prior := r.spec.Previous; prior != nil {
		projection.PreviousUpstream, projection.PreviousLocal = prior.UpstreamID, prior.ID
	}
	return projection
}

func (r *Response) Store(ctx context.Context, body []byte, doc oif.Document, fact *events.AttemptFact) ([]byte, oif.Document, *fault.Error) {
	if r == nil {
		return body, doc, nil
	}
	if !doc.Valid() {
		var err error
		doc, err = oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: int(r.service.maxResponseBytes)})
		if err != nil {
			return nil, oif.Document{}, malformedResponse()
		}
	} else if r.service.maxResponseBytes > 0 && int64(doc.Len()) > r.service.maxResponseBytes {
		return nil, oif.Document{}, malformedResponse()
	}
	upstream, valid := responseID(doc.Root())
	if !valid {
		return nil, oif.Document{}, malformedResponse()
	}
	state, _ := wire.FieldString(doc.Root(), "status")
	commitCtx, stop := CommitContext(ctx)
	defer stop()
	bind := r.bind
	if r.bindFn != nil {
		bind = r.bindFn
	}
	if err := bind(commitCtx, upstream, state, doc.Root(), fact); err != nil {
		if errors.Is(err, errResponseModel) {
			failure := fault.ServerError(http.StatusBadGateway, "resource_affinity", "The provider returned a response bound to a different model.")
			failure.NoRetry = true
			return nil, oif.Document{}, failure
		}
		if r.strict() {
			return nil, oif.Document{}, fault.ServerError(http.StatusInternalServerError, "continuation_unavailable", "The strict response contract could not be committed.")
		}
		return nil, oif.Document{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored response mapping could not be recorded.")
	}
	if r.deferred != nil {
		observation, err := openai.ObserveResponseDocumentUsage(doc)
		if err != nil {
			return nil, oif.Document{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned malformed response usage.")
		}
		if err := r.service.ObserveStoredResponseUsage(commitCtx, r.localID, observation.Status, observation.Usage, observation.Complete); err != nil {
			return nil, oif.Document{}, err
		}
	}
	if r.strict() {
		mapped, err := r.projection().Project(doc, "")
		if err != nil {
			return nil, oif.Document{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned an unbound response identity.")
		}
		return mapped.Bytes(), mapped, nil
	}
	mapped, err := r.projection().projectNonStrict(doc, doc.Root(), "", func(upstream string) string {
		return r.service.PreviousResponseLocal(commitCtx, r.spec.Identity, r.spec.Previous, upstream)
	})
	if err != nil {
		return nil, oif.Document{}, malformedResponse()
	}
	return mapped.Bytes(), mapped, nil
}

func malformedResponse() *fault.Error {
	return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed response object.")
}

func (r *Response) bind(ctx context.Context, upstream, state string, source oif.Value, fact *events.AttemptFact) error {
	var owner *events.Deferred
	var pending json.RawMessage
	if r.spec.Pending != nil {
		var err error
		owner, pending, err = r.spec.Pending(fact)
		if err != nil {
			return err
		}
	}
	identity := r.spec.Identity
	identity.UpstreamID = upstream
	res, err := r.service.store.GetByUpstream(ctx, identity)
	if errors.Is(err, resources.ErrNotFound) {
		res, err = r.put(ctx, identity, state, source, pending)
	} else if err == nil && !r.matchesModel(res) {
		return errResponseModel
	}
	if err != nil {
		return err
	}
	if owner != nil {
		if err := owner.Attach(res); err != nil {
			return err
		}
	}
	r.upstreamID, r.localID, r.deferred = upstream, res.ID, owner
	return nil
}

// The native identity index includes the target and route revision, but
// wildcard routes can serve multiple model pairs through that same target.
func (r *Response) matchesModel(res *resources.Resource) bool {
	var meta struct {
		Upstream string `json:"upstream_model"`
		Public   string `json:"public_model"`
	}
	if json.Unmarshal(res.Metadata, &meta) != nil || meta.Upstream != r.spec.Model {
		return false
	}
	if meta.Public != "" {
		return meta.Public == r.requestedModel
	}
	if res.RouteSlug == r.requestedModel {
		return true
	}
	// Legacy entries can prove their public name only for reversible targets.
	suffix, ok := routing.BindPinnedTarget(res.RouteSlug, r.spec.TargetPattern, meta.Upstream)
	return ok && suffix != "" && strings.TrimSuffix(res.RouteSlug, "*")+suffix == r.requestedModel
}

func (r *Response) put(ctx context.Context, id resources.NativeIdentity, state string, source oif.Value, pending json.RawMessage) (*resources.Resource, error) {
	metadata := map[string]json.RawMessage{}
	for _, name := range metadataFields() {
		if value, ok := source.Lookup(name); ok {
			metadata[name] = value.Bytes()
		}
	}
	if r.spec.Model != "" {
		metadata["upstream_model"], _ = json.Marshal(r.spec.Model)
	}
	// A wildcard route with a fixed target can map many public names to
	// the same provider model. Keep the original name for reads and resumes.
	if r.requestedModel != "" && r.requestedModel != id.RouteSlug {
		metadata["public_model"], _ = json.Marshal(r.requestedModel)
	}
	if pending != nil {
		metadata["pending_usage"] = pending
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	res := resources.Resource{
		Kind: id.Kind, APIKeyID: id.APIKeyID, RouteSlug: id.RouteSlug, ProviderID: id.ProviderID,
		ProviderRevisionID: id.ProviderRevisionID, RouteRevisionID: id.RouteRevisionID, TargetID: id.TargetID,
		SlotID: id.SlotID, CredentialID: id.CredentialID, UpstreamID: id.UpstreamID, State: cmp.Or(state, "created"), Metadata: encoded,
	}
	var seconds int64
	if json.Unmarshal(metadata["expires_at"], &seconds) == nil && seconds > 0 {
		res.ExpiresAt = new(time.Unix(seconds, 0).UTC())
	}
	if !r.strict() {
		return r.service.store.Put(ctx, &res)
	}
	if r.spec.Receipt == nil || r.spec.Receipt.Obligations.Continuation != "native_response_resource" {
		return nil, resources.ErrContract
	}
	expires := r.service.now().Add(resources.ContinuationLifetime - time.Second)
	if res.ExpiresAt == nil || expires.Before(*res.ExpiresAt) {
		res.ExpiresAt = &expires
	}
	contract := StoredResponseContract{Version: responseContractVersion, Receipt: *r.spec.Receipt, Binding: r.spec.Model}
	if previous := r.spec.Previous; previous != nil {
		res.ParentID = &previous.UUID
		contract.PreviousUpstreamID = previous.UpstreamID
	}
	payload, err := json.Marshal(contract)
	if err != nil {
		return nil, err
	}
	res.ContractVersion = &contract.Version
	return r.service.contracts.PutContract(ctx, &res, payload)
}
