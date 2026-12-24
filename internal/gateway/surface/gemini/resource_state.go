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
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
)

type geminiStateResource struct {
	family wire.Format
	kind   string
	prefix string
	noun   string
	plural string
}

type geminiStateResourceCall func(context.Context, *kernel.Run, authority.Authority, *resources.Resource, *kernel.Pin) *fault.Error

func (s stateSurface) stateResourceCall(w http.ResponseWriter, r *http.Request, descriptor geminiStateResource, use pinned.RetainedUse, op geminiStateResourceCall) {
	lookup := pinned.ResourceLookup{
		Kind: descriptor.kind, ID: strings.TrimPrefix(r.PathValue("name"), descriptor.prefix),
		Missing:    "No Gemini " + descriptor.noun + " with this name exists for this key.",
		Unreadable: "The Gemini " + descriptor.noun + " mapping could not be read.",
	}
	s.pinned.ServeResource(w, r, descriptor.family, true, s.kernel.Entry.StateBegin, func(ctx context.Context, x *kernel.Run, key authority.Authority) (resourcehttp.ResourceTarget, *fault.Error) {
		target, err := s.pinned.ResolveStateResource(ctx, x, key, lookup, "gemini", use)
		if err != nil {
			return resourcehttp.ResourceTarget{}, err
		}
		if target.Route.Fidelity.Strict() {
			return resourcehttp.ResourceTarget{}, fault.PolicyUnavailable("target_capability", "Strict routes do not serve Gemini "+descriptor.plural+".")
		}
		return target, nil
	}, func(ctx context.Context, x *kernel.Run, key authority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		return op(ctx, x, key, target.Resource, target.Pin)
	})
}

type geminiStateList struct {
	family      wire.Format
	kind        string
	noun        string
	responseKey string
	cursor      func(url.Values) (int, string, *fault.Error)
	project     func(context.Context, *resources.Resource) ([]byte, *fault.Error)
	projectPage func(context.Context, []*resources.Resource) ([]json.RawMessage, *fault.Error)
}

func (s stateSurface) listStateResources(w http.ResponseWriter, r *http.Request, descriptor geminiStateList) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, descriptor.family, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	pageSize, pageToken, cursorErr := descriptor.cursor(r.URL.Query())
	if cursorErr != nil {
		s.kernel.Entry.Refuse(x, w, cursorErr)
		return
	}
	rows, continuation, listErr := s.pinned.ListedResourcePage(authority.ID, "pageToken", pageSize, pageToken, func(cursor resources.ListCursor, count int) ([]*resources.Resource, *fault.Error) {
		listed, err := s.store.ListKindsPage(r.Context(), []string{descriptor.kind}, authority.ID, count, cursor, false)
		if errors.Is(err, resources.ErrNotFound) {
			param := "pageToken"
			return nil, fault.InvalidRequest("invalid_value", "pageToken must identify a Gemini "+descriptor.noun+" owned by this key.", &param)
		}
		if err != nil {
			return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The Gemini "+descriptor.noun+" list could not be read.")
		}
		return listed, nil
	}, func(rows []*resources.Resource) ([]*fault.Error, *fault.Error) {
		return s.pinned.AuthorizeListedResources(r.Context(), authority, rows)
	})
	if listErr != nil {
		s.kernel.Entry.Refuse(x, w, listErr)
		return
	}
	var items []json.RawMessage
	if descriptor.projectPage != nil {
		var projectErr *fault.Error
		items, projectErr = descriptor.projectPage(r.Context(), rows)
		if projectErr != nil {
			s.kernel.Entry.Refuse(x, w, projectErr)
			return
		}
	} else {
		items = make([]json.RawMessage, 0, len(rows))
		for _, row := range rows {
			item, projectErr := descriptor.project(r.Context(), row)
			if projectErr != nil {
				s.kernel.Entry.Refuse(x, w, projectErr)
				return
			}
			items = append(items, item)
		}
	}
	response := map[string]any{descriptor.responseKey: items}
	if continuation != "" {
		response["nextPageToken"] = continuation
	}
	s.kernel.Settle.WriteStateJSON(w, x, kernel.MustJSON(response))
}
