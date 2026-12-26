package refs

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

const ContinuationHeader = "X-OLP-Continuation"
const submissionHeader = "X-OLP-Submission-ID"
const handleHeader = "X-OLP-Continuation-Handle"

type ContinuationRequest struct {
	Request   *wire.Request
	Headers   http.Header
	Query     url.Values
	Authority *authority.Authority
	Snapshot  *routing.View
}

type Continuation struct {
	service           *Service
	submission, owner string
	request           *wire.Request
	headers           http.Header
	query             url.Values
	resource          *resources.Resource
	stored            *StoredContinuation
	Version           string
	Parent            *resources.Resource
	ParentState       *StoredContinuation
	Replay            *interaction.Delivery
}

func (c *Continuation) ID() string { return c.resource.ID }

func (c *Continuation) Prior() *interaction.Continuation {
	if c.ParentState == nil {
		return nil
	}
	return c.ParentState.Interaction
}

type StoredContinuation struct {
	Version         string                    `json:"version"`
	Source          json.RawMessage           `json:"source"`
	Receipt         oif.Receipt               `json:"receipt"`
	Binding         string                    `json:"binding"`
	Interaction     *interaction.Continuation `json:"interaction,omitempty"`
	Delivery        interaction.Delivery      `json:"delivery"`
	SemanticHeaders http.Header               `json:"semantic_headers"`
	Query           url.Values                `json:"query"`
}

func ContinuationError(code, message string) *fault.Error {
	return fault.ServerError(http.StatusConflict, code, message)
}

func DecodeStoredContinuation(payload []byte) (*StoredContinuation, error) {
	if len(payload) > resources.MaxContinuationBytes {
		return nil, resources.ErrContract
	}
	var state StoredContinuation
	if err := json.Unmarshal(payload, &state); err != nil || state.Version != interaction.ContinuationV1 || len(state.Source) == 0 || state.Binding == "" {
		return nil, resources.ErrContract
	}
	return &state, nil
}

func (s *Service) PrepareContinuation(ctx context.Context, req ContinuationRequest, authorize func(context.Context, *resources.Resource, *StoredContinuation) *fault.Error) (*Continuation, *fault.Error) {
	values := req.Headers.Values(ContinuationHeader)
	submission := req.Headers.Values(submissionHeader)
	handles := req.Headers.Values(handleHeader)
	if len(values) == 0 && len(submission) == 0 && len(handles) == 0 {
		return nil, nil
	}
	if len(values) != 1 || values[0] != interaction.ContinuationV1 || len(submission) != 1 || len(handles) > 1 || req.Request.Family != wire.Chat {
		return nil, fault.InvalidRequest("state_carrier", "Provide the tested chat-anthropic-tools-v1 continuation contract and one submission identity.", nil)
	}
	route, _, ok := req.Snapshot.ResolveRoute(req.Request.Route)
	if !ok || !route.Fidelity.Strict() {
		return nil, fault.InvalidRequest("state_carrier", "Negotiated continuation requires a strict route.", nil)
	}
	if !req.Authority.Allows("inference", route.Slug, route.ProjectID, s.now()) {
		return nil, fault.PermissionError("route_forbidden", "This key is not authorized for the continuation route.")
	}
	if !req.Authority.Policy.AllowProviderState {
		return nil, fault.InvalidRequest("policy_conflict", "Encrypted native continuation requires allow_provider_state on this API key.", nil)
	}
	if !s.contracts.Encrypted() {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Encrypted continuation authority is not configured.")
	}
	c := &Continuation{service: s, owner: req.Authority.ID, Version: values[0], submission: submission[0], request: req.Request, headers: continuationSemanticHeaders(req.Headers), query: req.Query}
	// Existing ready delivery is recoverable for the resource lifetime even after
	// the shorter window for claiming a fresh submission has closed.
	res, payload, err := s.contracts.FindSubmission(ctx, req.Authority.ID, c.submission)
	if err == nil {
		state, e := DecodeStoredContinuation(payload)
		if e != nil {
			return nil, ContinuationError("continuation_unavailable", "The stored continuation contract is unavailable.")
		}
		parentMatches := res.ParentID == nil && len(handles) == 0 || res.ParentID != nil && len(handles) == 1 && handles[0] == resources.LocalID(resources.KindContinuation, *res.ParentID)
		if !parentMatches || !maps.EqualFunc(state.SemanticHeaders, c.headers, slices.Equal) || !maps.EqualFunc(state.Query, req.Query, slices.Equal) || !interaction.SameSource(state.Source, req.Request.OIF().Document().Bytes()) || res.RouteSlug != route.Slug {
			return nil, ContinuationError("continuation_mismatch", "This submission identity belongs to a different request.")
		}
		if e := authorize(ctx, res, state); e != nil {
			return nil, e
		}
		if res.State != resources.StateReady || state.Interaction == nil {
			return nil, ContinuationError("continuation_outcome_unknown", "This submission already reserved provider work; no fresh inference will run. Recover only after a ready result is available.")
		}
		c.resource, c.stored, c.Replay = res, state, &state.Delivery
		return c, nil
	}
	if !errors.Is(err, resources.ErrNotFound) {
		return nil, ContinuationError("continuation_unavailable", "The stored continuation contract is unavailable.")
	}
	if err := resources.ValidateSubmission(c.submission, s.now()); err != nil {
		return nil, fault.InvalidRequest("invalid_submission_identity", "Provide a timestamp.UUID submission identity from the last fifteen minutes, allowing five minutes of clock skew.", nil)
	}
	if len(handles) == 0 {
		return c, nil
	}
	res, payload, err = s.contracts.ReadContract(ctx, resources.KindContinuation, req.Authority.ID, handles[0])
	if err != nil || res.State != resources.StateReady {
		return nil, ContinuationError("continuation_unavailable", "The continuation handle is expired, incomplete, or unavailable to this key.")
	}
	state, err := DecodeStoredContinuation(payload)
	if err != nil || state.Interaction == nil || res.RouteSlug != route.Slug {
		return nil, ContinuationError("continuation_mismatch", "The continuation handle does not belong to this route and contract.")
	}
	// Different concrete models may share both a route and a provider target.
	if model, _ := upstreamString(state.Source, "model"); model != req.Request.Route {
		return nil, ContinuationError("continuation_mismatch", "The continuation handle does not belong to this model.")
	}
	// The pinned planning boundary resolves and authorizes this historical
	// provider once, after the owner-scoped encrypted handle has been read.
	// Delivery replay and public recovery still authorize directly below.
	c.Parent, c.ParentState = res, state
	return c, nil
}

func (c *Continuation) Claim(ctx context.Context, route *routing.Route, plan *interaction.Plan, a routing.Attempt, slot routing.Slot) error {
	if c == nil || !plan.ToolContinuation() {
		return resources.ErrContract
	}
	if c.resource != nil {
		return resources.ErrTransition
	}
	expires := c.service.now().Add(resources.ContinuationLifetime - time.Second)
	version := interaction.ContinuationV1
	models := map[string]string{"upstream_model": a.UpstreamModel}
	if c.request.Route != route.Slug {
		models["public_model"] = c.request.Route
	}
	metadata, _ := json.Marshal(models)
	r := &resources.Resource{Kind: resources.KindContinuation, APIKeyID: c.owner, RouteSlug: route.Slug, ProviderID: a.ProviderID, ProviderRevisionID: a.ProviderRevisionID, RouteRevisionID: route.RevisionID, TargetID: a.TargetID, SlotID: slot.ID, CredentialID: slot.CredentialID, Metadata: metadata, ExpiresAt: &expires, ContractVersion: &version, SubmissionID: &c.submission}
	if c.Parent != nil {
		r.ParentID = &c.Parent.UUID
	}
	state := &StoredContinuation{Version: version, Source: c.request.OIF().Document().Bytes(), Receipt: plan.Receipt(), Binding: a.UpstreamModel, SemanticHeaders: c.headers, Query: c.query}
	payload, err := json.Marshal(state)
	if err != nil {
		return err
	}
	res, created, err := c.service.contracts.ClaimForDispatch(ctx, r, payload)
	if err != nil {
		return err
	}
	if !created {
		return resources.ErrTransition
	}
	c.resource, c.stored = res, state
	return nil
}

func (c *Continuation) Commit(ctx context.Context, state *interaction.Continuation, delivery interaction.Delivery) error {
	if c == nil || c.resource == nil || c.stored == nil {
		return resources.ErrContract
	}
	if err := c.service.validateToolDelivery(delivery); err != nil {
		return err
	}
	completed := *c.stored
	completed.Interaction, completed.Delivery = state, delivery
	payload, err := json.Marshal(&completed)
	if err != nil {
		return err
	}
	if len(payload) > resources.MaxContinuationBytes {
		return resources.ErrPayloadTooLarge
	}
	return c.service.contracts.CompleteContinuation(ctx, c.resource, payload)
}

func (c *Continuation) MarkUnknown(ctx context.Context) {
	if c == nil || c.resource == nil {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = c.service.contracts.MarkUnknown(cleanup, c.resource)
}

func (s *Service) validateToolDelivery(delivery interaction.Delivery) error {
	for _, frame := range delivery.Frames {
		if int64(len(frame)+8) > s.maxEventBytes {
			return wire.ErrEventTooLarge
		}
	}
	if int64(len(delivery.Body)) > s.maxResponseBytes {
		return invoke.ErrResponseTooLarge
	}
	return nil
}

// Only semantic controls enter encrypted correspondence, never authentication,
// tracing, cookies, helper headers or transient SDK transport settings.
func continuationSemanticHeaders(input http.Header) http.Header {
	out := http.Header{}
	for name, values := range input {
		key := http.CanonicalHeaderKey(name)
		if connectors.IsServingIdentityHeader(key) {
			out[key] = append(out[key], values...)
			continue
		}
		switch key {
		case "Anthropic-Version", "Anthropic-Beta", "Openai-Beta", "Openai-Version", "Api-Version", "Idempotency-Key", "X-Idempotency-Key":
			out[key] = append(out[key], values...)
		default:
			if strings.HasPrefix(key, "X-Amzn-Bedrock-") {
				out[key] = append(out[key], values...)
			}
		}
	}
	return out
}

func (s *Service) RecoverContinuation(ctx context.Context, authority *authority.Authority, snapshot *routing.View, submissionID, handle string) (*resources.Resource, *StoredContinuation, *routing.Route, *fault.Error) {
	var res *resources.Resource
	var payload []byte
	var err error
	if submissionID != "" {
		res, payload, err = s.contracts.FindSubmission(ctx, authority.ID, submissionID)
	} else {
		res, payload, err = s.contracts.ReadContract(ctx, resources.KindContinuation, authority.ID, handle)
	}
	if err != nil {
		return nil, nil, nil, fault.NotFoundError("continuation_unavailable", "No unexpired continuation with this identity is available to this key.")
	}
	route, exists := snapshot.FindRoute(res.RouteSlug)
	if !exists || !authority.Allows("inference", route.Slug, route.ProjectID, s.now()) {
		return nil, nil, nil, fault.NotFoundError("continuation_unavailable", "The continuation is unavailable to this key.")
	}
	state, err := DecodeStoredContinuation(payload)
	if err != nil {
		return nil, nil, nil, ContinuationError("continuation_unavailable", "The stored contract is unavailable.")
	}
	return res, state, &route, nil
}
