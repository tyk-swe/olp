package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	genrefs "github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s surface) responseCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op func(context.Context, *kernel.Run, *resources.Resource, *genrefs.StoredResponseContract, *kernel.Pin) *fault.Error) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.Responses, false)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	if !authority.Policy.AllowProviderState {
		s.kernel.Entry.Refuse(x, w, genrefs.ProviderStateForbidden())
		return
	}
	res, contract, err := s.kernel.Refs.ReadResponseResource(r.Context(), authority.ID, r.PathValue("id"))
	if errors.Is(err, resources.ErrNotFound) {
		s.kernel.Entry.Refuse(x, w, fault.NotFoundError("not_found", "No stored response with this identifier exists for this key."))
		return
	}
	if err != nil {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored response could not be read."))
		return
	}
	p, route, e := s.kernel.Retained.AdmitStoredResponse(r.Context(), x, authority, res, contract, use)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	x.Plan.Leg.Route = route
	ctx, cancel := s.kernel.Retained.StateDeadline(r.Context(), route)
	defer cancel()
	defer s.kernel.Settle.ResourceSettle(ctx, x, p)
	if e := s.kernel.Retained.ReserveStateAndSlot(ctx, x, authority, p, route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if e := op(ctx, x, res, contract, p); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
	}
}

func (s surface) responseUpstream(ctx context.Context, x *kernel.Run, res *resources.Resource, contract *genrefs.StoredResponseContract, p *kernel.Pin, method, suffix string, body []byte, w http.ResponseWriter, query url.Values) *fault.Error {
	endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, p.Provider.Connector().ResponsesPath(suffix), query)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, method, endpoint, body, "application/json")
	if failure != nil {
		return s.storedResponseUpstreamError(ctx, res.ID, failure)
	}
	defer func() { _ = resp.Body.Close() }()

	result, err := resp.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider response could not be read.")
	}
	doc, parseErr := oif.ParseJSON(result, oif.Limits{MaxBytes: int(s.kernel.Entry.Config.MaxResponseBytes)})
	if parseErr != nil {
		if res.Kind == resources.KindStrictResponse {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The retained provider returned an invalid native response.")
		}
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed response object.")
	}
	var native genrefs.NativeResponse
	if res.Kind == resources.KindStrictResponse {
		native, err = genrefs.ValidateNativeResponse(doc, "", res.UpstreamID)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The retained provider returned an invalid native response identity or grammar.")
		}
	} else {
		id, present := doc.Root().Lookup("id")
		upstream, valid := id.Text()
		if !present || !valid || upstream != res.UpstreamID {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned an unbound response identity.")
		}
	}
	observation, err := openai.ObserveResponseDocumentUsage(doc)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned malformed response usage.")
	}
	if observation.Status == "completed" {
		output, present := doc.Root().Lookup("output")
		if !present || output.Kind() != oif.Array {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned an invalid completed response output.")
		}
	}
	resp.Exchange.Complete(kernel.ClassSuccess)
	commitCtx, stopCommit := genrefs.CommitContext(ctx)
	defer stopCommit()
	if e := s.applyResponseObservation(commitCtx, res.ID, observation); e != nil {
		return e
	}
	nativeStatus := observation.Status
	var out []byte
	if res.Kind == resources.KindStrictResponse {
		projection := genrefs.ResponseProjection{UpstreamID: res.UpstreamID, LocalID: res.ID, Route: res.RouteSlug}
		projection.PreviousUpstream, projection.PreviousLocal, err = responseParentProjection(res, contract)
		if err != nil {
			return fault.ServerError(http.StatusConflict, "provider_resource_unavailable", "The retained parent response cannot be reconstructed.")
		}
		strictResultDoc, err := native.Project(projection)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The retained provider response could not be projected to its local identities.")
		}
		if nativeStatus == "failed" {
			strictResultDoc, err = fault.RedactNativeFailureDocument(strictResultDoc, x.Accounting.Sensitive())
			if err != nil {
				return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider failure contained unsafe native fields.")
			}
		}
		out = strictResultDoc.Bytes()
	} else {
		var projected oif.Document
		projected, err = oif.Apply(doc, []oif.Change{
			{Pointer: "/id", Value: genrefs.QuotedResponseID(res.ID), Origin: oif.ResourceBinding, Reason: "owner-scoped retained response"},
			{Pointer: "/model", Value: genrefs.QuotedResponseID(res.RouteSlug), Origin: oif.IdentityBinding, Reason: "published response model"},
		})
		if err == nil {
			out, err = s.kernel.Refs.MapPreviousResponse(commitCtx, projected.Bytes(), res.NativeIdentity(), nil)
		}
	}
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed response object.")
	}
	out, err = genrefs.ProjectBody(out, oif.Limits{MaxBytes: int(s.kernel.Entry.Config.MaxResponseBytes)}, s.storedResultResolver(commitCtx, res))
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "resource_affinity", "The retained provider returned an unowned result reference.")
	}
	if method == http.MethodPost && res.Kind == resources.KindStrictResponse {
		current, present := x.Snapshot().FindRoute(res.RouteSlug)
		if !present || pinned.RetainedContract(true, current.Fidelity, pinned.RetainedRetrieval) != nil || s.kernel.CheckRouteFidelity(ctx, &current) != nil {
			// Cancellation remains available for cleanup, but cannot return content
			// that the same resource's retrieval guard forbids.
			out, _ = json.Marshal(map[string]string{"id": res.ID, "object": "response", "status": nativeStatus})
		}
	}
	s.kernel.Settle.WriteStateJSON(w, x, out, resp.Exchange)
	return nil
}

func (s surface) getResponse(w http.ResponseWriter, r *http.Request) {
	s.responseCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, res *resources.Resource, contract *genrefs.StoredResponseContract, p *kernel.Pin) *fault.Error {
		query, stream, e := responseRetrievalQuery(r.URL.RawQuery)
		if e != nil {
			return e
		}
		if stream {
			return s.streamStoredResponse(ctx, w, x, res, contract, p, query)
		}
		return s.responseUpstream(ctx, x, res, contract, p, http.MethodGet, "/"+url.PathEscape(res.UpstreamID), nil, w, query)
	})
}

func (s surface) cancelResponse(w http.ResponseWriter, r *http.Request) {
	s.responseCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, res *resources.Resource, contract *genrefs.StoredResponseContract, p *kernel.Pin) *fault.Error {
		return s.responseUpstream(ctx, x, res, contract, p, http.MethodPost, "/"+url.PathEscape(res.UpstreamID)+"/cancel", []byte(`{}`), w, nil)
	})
}

func (s surface) deleteResponse(w http.ResponseWriter, r *http.Request) {
	s.responseCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, res *resources.Resource, _ *genrefs.StoredResponseContract, p *kernel.Pin) *fault.Error {
		endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, p.Provider.Connector().ResponsesPath("/"+url.PathEscape(res.UpstreamID)), nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodDelete, endpoint, nil, "")
		if failure != nil {
			if failure.Status == http.StatusNotFound {
				commitCtx, stopCommit := genrefs.CommitContext(ctx)
				defer stopCommit()
				_ = s.store.Tombstone(commitCtx, res.ID)
				return fault.NotFoundError("not_found", "No stored response with this identifier exists for this key.")
			}
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()

		result, _ := resp.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
		resp.Exchange.Complete(kernel.ClassSuccess)
		// The provider already deleted the response: the mapping must follow
		// even when the client has gone.
		commitCtx, stopCommit := genrefs.CommitContext(ctx)
		defer stopCommit()
		if err := s.store.Tombstone(commitCtx, res.ID); err != nil {
			return fault.ServerError(http.StatusInternalServerError, "internal_error", "The response mapping could not be deleted.")
		}
		out, err := genrefs.RewriteID(result, "id", res.ID)
		if err != nil {
			encoded, _ := json.Marshal(res.ID)
			out, _ = json.Marshal(map[string]json.RawMessage{
				"id": encoded, "object": json.RawMessage(`"response"`), "deleted": json.RawMessage(`true`),
			})
		}
		s.kernel.Settle.WriteStateJSON(w, x, out, resp.Exchange)
		return nil
	})
}

func (s surface) responseInputItems(w http.ResponseWriter, r *http.Request) {
	s.responseCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, res *resources.Resource, _ *genrefs.StoredResponseContract, p *kernel.Pin) *fault.Error {
		query := url.Values{}
		for _, name := range []string{"limit", "after", "order"} {
			if value := r.URL.Query().Get(name); value != "" {
				query.Set(name, value)
			}
		}
		endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, p.Provider.Connector().ResponsesPath("/"+url.PathEscape(res.UpstreamID)+"/input_items"), query)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
		if failure != nil {
			return s.storedResponseUpstreamError(ctx, res.ID, failure)
		}
		defer func() { _ = resp.Body.Close() }()

		result, err := resp.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider response could not be read.")
		}
		document, err := oif.ParseJSON(result, oif.Limits{MaxBytes: int(s.kernel.Entry.Config.MaxResponseBytes)})
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned invalid input items.")
		}
		refs, err := genrefs.InInputItems(document)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned input items with unbound resource references.")
		}
		resp.Exchange.Complete(kernel.ClassSuccess)
		projected, err := genrefs.ProjectInputItems(document, refs, s.storedResultResolver(ctx, res))
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned input items with unbound resource references.")
		}
		s.kernel.Settle.WriteStateJSON(w, x, projected.Bytes(), resp.Exchange)
		return nil
	})
}

func responseRetrievalQuery(raw string) (url.Values, bool, *fault.Error) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false, fault.InvalidRequest("invalid_request", "The response retrieval query is malformed.", nil)
	}
	stream := false
	includes := []string{
		"file_search_call.results", "web_search_call.results", "web_search_call.action.sources",
		"message.input_image.image_url", "computer_call_output.output.image_url",
		"code_interpreter_call.outputs", "reasoning.encrypted_content", "message.output_text.logprobs",
	}
	for name, values := range query {
		if len(values) == 0 || len(values) > 16 || name != "include" && name != "include[]" && len(values) != 1 {
			return nil, false, fault.InvalidRequest("invalid_request", "Response retrieval query controls must occur once.", nil)
		}
		switch name {
		case "stream":
			if values[0] != "true" && values[0] != "false" {
				return nil, false, fault.InvalidRequest("invalid_request", "stream must be true or false.", nil)
			}
			stream = values[0] == "true"
		case "starting_after":
			if _, err := strconv.ParseUint(values[0], 10, 63); err != nil {
				return nil, false, fault.InvalidRequest("invalid_request", "starting_after must be a non-negative event sequence.", nil)
			}
		case "include_obfuscation":
			if values[0] != "true" && values[0] != "false" {
				return nil, false, fault.InvalidRequest("invalid_request", "include_obfuscation must be true or false.", nil)
			}
		case "include", "include[]":
			for _, value := range values {
				if !slices.Contains(includes, value) {
					return nil, false, fault.InvalidRequest("invalid_request", "The response include selector is not qualified.", nil)
				}
			}
		default:
			return nil, false, fault.InvalidRequest("invalid_request", "The response retrieval query has an unsupported control.", nil)
		}
	}
	if query.Has("include") && query.Has("include[]") {
		return nil, false, fault.InvalidRequest("invalid_request", "Use one include selector spelling for response retrieval.", nil)
	}
	if !stream && query.Has("starting_after") {
		return nil, false, fault.InvalidRequest("invalid_request", "starting_after requires stream=true.", nil)
	}
	if !stream {
		return query, false, nil
	}
	query.Set("stream", "true")
	return query, true, nil
}

func responseParentProjection(res *resources.Resource, contract *genrefs.StoredResponseContract) (string, string, error) {
	if res.ParentID == nil {
		return "", "", nil
	}
	if contract == nil || contract.PreviousUpstreamID == "" {
		return "", "", resources.ErrContract
	}
	return contract.PreviousUpstreamID, resources.LocalID(resources.KindStrictResponse, *res.ParentID), nil
}

func (s surface) storedResultResolver(ctx context.Context, res *resources.Resource) genrefs.Resolve {
	find := genrefs.NativeResultLookup(ctx, s.store, res.NativeIdentity(), &res.CreatedAt)
	return func(kind, upstream string) (string, error) {
		bound, err := find(kind, upstream)
		if err != nil {
			return "", err
		}
		return bound.ID, nil
	}
}
