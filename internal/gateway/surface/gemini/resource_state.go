package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
)

type geminiStateResource struct {
	family wire.Format
	kind   string
	prefix string
	noun   string
	plural string
}

type geminiStateResourceCall func(context.Context, *kernel.Call, keyauthority.Authority, *resources.Resource, *kernel.Pin) *fault.Error

func (s stateSurface) stateResourceCall(w http.ResponseWriter, r *http.Request, descriptor geminiStateResource, use kernel.RetainedUse, op geminiStateResourceCall) {
	x, authority, done := s.kernel.StateBegin(w, r, descriptor.family)
	if done {
		return
	}
	defer s.kernel.Gate.Release(r.Context())
	missing := func() *fault.Error {
		return fault.NotFoundError("not_found", "No Gemini "+descriptor.noun+" with this name exists for this key.")
	}
	localID := strings.TrimPrefix(r.PathValue("name"), descriptor.prefix)
	res, err := s.store.Get(r.Context(), descriptor.kind, authority.ID, localID)
	if errors.Is(err, resources.ErrNotFound) {
		s.kernel.Refuse(x, w, missing())
		return
	}
	if err != nil {
		s.kernel.Refuse(x, w, fault.ServerError(http.StatusInternalServerError, "internal_error", "The Gemini "+descriptor.noun+" mapping could not be read."))
		return
	}
	p, route, pinErr := s.kernel.ResolveResource(r.Context(), x, authority, res, "batch", use)
	if pinErr != nil {
		s.kernel.Refuse(x, w, pinErr)
		return
	}
	if !p.Provider.Connector().Supports("batch", "gemini", "unary") || !p.Provider.Supports(p.Model, "batch", "gemini", "unary") {
		s.kernel.Refuse(x, w, missing())
		return
	}
	if route.Fidelity.Strict() {
		s.kernel.Refuse(x, w, kernel.PolicyUnavailable("target_capability", "Strict routes do not serve Gemini "+descriptor.plural+"."))
		return
	}
	x.Route = route
	ctx, cancel := s.kernel.StateDeadline(r.Context(), route)
	defer cancel()
	defer s.kernel.ResourceSettle(ctx, x, p)
	if err := s.gates(ctx, x, authority, p, route, false); err != nil {
		s.kernel.Refuse(x, w, err)
		return
	}
	if err := op(ctx, x, authority, res, p); err != nil {
		s.kernel.Refuse(x, w, err)
	}
}

type geminiStateList struct {
	family      wire.Format
	kind        string
	noun        string
	responseKey string
	cursor      func(url.Values) (int, string, *fault.Error)
	project     func(context.Context, *resources.Resource) ([]byte, *fault.Error)
}

func (s stateSurface) listStateResources(w http.ResponseWriter, r *http.Request, descriptor geminiStateList) {
	x, authority, done := s.kernel.StateBegin(w, r, descriptor.family)
	if done {
		return
	}
	defer s.kernel.Gate.Release(r.Context())
	pageSize, pageToken, cursorErr := descriptor.cursor(r.URL.Query())
	if cursorErr != nil {
		s.kernel.Refuse(x, w, cursorErr)
		return
	}
	rows, continuation, listErr := s.kernel.ListedResourcePage(authority.ID, "pageToken", pageSize, pageToken, func(cursor resources.ListCursor, count int) ([]*resources.Resource, *fault.Error) {
		listed, err := s.store.ListKindsPage(r.Context(), []string{descriptor.kind}, authority.ID, count, cursor, false)
		if errors.Is(err, resources.ErrNotFound) {
			param := "pageToken"
			return nil, fault.InvalidRequest("invalid_value", "pageToken must identify a Gemini "+descriptor.noun+" owned by this key.", &param)
		}
		if err != nil {
			return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The Gemini "+descriptor.noun+" list could not be read.")
		}
		return listed, nil
	}, func(row *resources.Resource) *fault.Error {
		return s.kernel.AuthorizeListedResource(r.Context(), authority, row)
	})
	if listErr != nil {
		s.kernel.Refuse(x, w, listErr)
		return
	}
	items := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		item, projectErr := descriptor.project(r.Context(), row)
		if projectErr != nil {
			s.kernel.Refuse(x, w, projectErr)
			return
		}
		items = append(items, item)
	}
	response := map[string]any{descriptor.responseKey: items}
	if continuation != "" {
		response["nextPageToken"] = continuation
	}
	s.kernel.WriteStateJSON(w, x, kernel.MustJSON(response))
}
