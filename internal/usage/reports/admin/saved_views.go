package admin

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage/param"
	"github.com/tyk-swe/olp/internal/usage/savedviews"
)

type savedViewListResponse struct {
	Items []savedviews.SavedView `json:"items"`
}

type createSavedViewRequest struct {
	Name       string             `json:"name"`
	Scope      string             `json:"scope"`
	Visibility string             `json:"visibility"`
	ProjectID  *string            `json:"project_id"`
	Filters    savedviews.Filters `json:"filters"`
}

type updateSavedViewRequest struct {
	Name       *string             `json:"name"`
	Visibility *string             `json:"visibility"`
	ProjectID  *string             `json:"project_id"`
	Filters    *savedviews.Filters `json:"filters"`
}

func canViewSavedView(p authz.Principal, v savedviews.SavedView) error {
	switch v.Visibility {
	case savedviews.VisibilityPersonal:
		if v.OwnerUserID != p.UserID() {
			return problem.NotFound
		}
		return nil
	case savedviews.VisibilityProject:
		return p.Project(v.ProjectID, authz.View)
	case savedviews.VisibilityInstallation:
		return p.Project(nil, authz.View)
	default:
		return problem.NotFound
	}
}

func canEditSavedView(p authz.Principal, vis savedviews.Visibility, projectID *string, ownerUserID string) error {
	switch vis {
	case savedviews.VisibilityPersonal:
		if ownerUserID != "" && ownerUserID != p.UserID() {
			return problem.NotFound
		}
		return nil
	case savedviews.VisibilityProject:
		if err := p.Project(projectID, authz.Change); err != nil {
			return err
		}
		if p.AllProjects {
			return p.Authorize(authz.Configure)
		}
		return nil
	case savedviews.VisibilityInstallation:
		if err := p.Project(nil, authz.Change); err != nil {
			return err
		}
		return p.Authorize(authz.Configure)
	default:
		return problem.Forbidden()
	}
}

func (s *API) listSavedViews(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	query := r.URL.Query()
	lq := savedviews.ListQuery{
		OwnerUserID: p.UserID(),
		AllProjects: p.AllProjects,
		ProjectIDs:  p.ProjectIDs(),
	}
	if rawScope := param.Text(query, "scope"); rawScope != nil {
		sc, err := savedviews.ParseScope(*rawScope)
		if err != nil {
			return httpkit.Reply{}, err
		}
		lq.Scope = &sc
	}
	if rawVis := param.Text(query, "visibility"); rawVis != nil {
		vis, err := savedviews.ParseVisibility(*rawVis)
		if err != nil {
			return httpkit.Reply{}, err
		}
		if vis == savedviews.VisibilityInstallation {
			if err := p.Project(nil, authz.View); err != nil {
				return httpkit.Reply{}, err
			}
		}
		lq.Visibility = &vis
	}
	projectID, err := param.UUID(query, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if projectID != nil {
		if err := p.Project(projectID, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
		lq.ProjectID = projectID
	}

	items, err := savedviews.List(r.Context(), s.Access.Pool, lq)
	if err != nil {
		return httpkit.Reply{}, err
	}
	for i := range items {
		items[i].CanEdit = canEditSavedView(p, items[i].Visibility, items[i].ProjectID, items[i].OwnerUserID) == nil
	}
	return httpkit.OK(savedViewListResponse{Items: items}), nil
}

func loadSavedView(r *http.Request, p authz.Principal, q database.Queryer) (savedviews.SavedView, error) {
	id, err := httpkit.IDParam(r, "saved_view_id")
	if err != nil {
		return savedviews.SavedView{}, err
	}
	view, err := savedviews.Get(r.Context(), q, id)
	if err != nil {
		return savedviews.SavedView{}, err
	}
	if err := canViewSavedView(p, view); err != nil {
		return savedviews.SavedView{}, err
	}
	return view, nil
}

func loadEditableSavedView(r *http.Request, p authz.Principal, q database.Queryer) (savedviews.SavedView, error) {
	view, err := loadSavedView(r, p, q)
	if err != nil {
		return savedviews.SavedView{}, err
	}
	if err := canEditSavedView(p, view.Visibility, view.ProjectID, view.OwnerUserID); err != nil {
		return savedviews.SavedView{}, err
	}
	if err := httpkit.Match(r, view.ETag); err != nil {
		return savedviews.SavedView{}, err
	}
	return view, nil
}

func (s *API) getSavedView(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	view, err := loadSavedView(r, p, s.Access.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}
	view.CanEdit = canEditSavedView(p, view.Visibility, view.ProjectID, view.OwnerUserID) == nil
	return httpkit.Detail(view, view.ETag), nil
}

func (s *API) createSavedView(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var body createSavedViewRequest
	if err := httpkit.DecodeUnique(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	name, err := savedviews.ValidateName(body.Name)
	if err != nil {
		return httpkit.Reply{}, err
	}
	scope, err := savedviews.ParseScope(body.Scope)
	if err != nil {
		return httpkit.Reply{}, err
	}
	vis, err := savedviews.ParseVisibility(body.Visibility)
	if err != nil {
		return httpkit.Reply{}, err
	}
	projectID, err := savedviews.ValidateVisibilityScope(vis, body.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := canEditSavedView(p, vis, projectID, p.UserID()); err != nil {
		return httpkit.Reply{}, err
	}
	filters, err := body.Filters.NormalizeAndValidate(scope)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if filters.ProjectID != nil {
		if err := p.Project(filters.ProjectID, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
	}

	view, err := savedviews.Create(r.Context(), s.Access.Pool, savedviews.CreateParams{
		Name:        name,
		Scope:       scope,
		Visibility:  vis,
		ProjectID:   projectID,
		OwnerUserID: p.UserID(),
		Filters:     filters,
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	view.CanEdit = true
	return httpkit.Reply{
		Status:   http.StatusCreated,
		Body:     view,
		ETag:     view.ETag,
		Location: "/api/v1/saved-views/" + view.ID,
	}, nil
}

func (s *API) updateSavedView(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	existing, err := loadEditableSavedView(r, p, s.Access.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}

	var body updateSavedViewRequest
	if err := httpkit.DecodeUnique(r, &body); err != nil {
		return httpkit.Reply{}, err
	}

	name := existing.Name
	if body.Name != nil {
		if name, err = savedviews.ValidateName(*body.Name); err != nil {
			return httpkit.Reply{}, err
		}
	}
	vis := existing.Visibility
	if body.Visibility != nil {
		if vis, err = savedviews.ParseVisibility(*body.Visibility); err != nil {
			return httpkit.Reply{}, err
		}
	}
	projectID := existing.ProjectID
	if body.ProjectID != nil {
		projectID = body.ProjectID
	} else if vis != savedviews.VisibilityProject {
		projectID = nil
	}
	if projectID, err = savedviews.ValidateVisibilityScope(vis, projectID); err != nil {
		return httpkit.Reply{}, err
	}
	if err := canEditSavedView(p, vis, projectID, existing.OwnerUserID); err != nil {
		return httpkit.Reply{}, err
	}

	filters := existing.Filters
	if body.Filters != nil {
		if filters, err = body.Filters.NormalizeAndValidate(existing.Scope); err != nil {
			return httpkit.Reply{}, err
		}
	}
	// Moving a view publishes its stored filters anew, so it needs the same
	// project access as sending them.
	moved := vis != existing.Visibility || projectID != nil && *projectID != *existing.ProjectID
	if filters.ProjectID != nil && (body.Filters != nil || moved) {
		if err := p.Project(filters.ProjectID, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
	}

	updated, err := savedviews.Update(r.Context(), s.Access.Pool, savedviews.UpdateParams{
		ID:         existing.ID,
		ETag:       existing.ETag,
		Name:       name,
		Visibility: vis,
		ProjectID:  projectID,
		Filters:    filters,
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	updated.CanEdit = canEditSavedView(p, updated.Visibility, updated.ProjectID, updated.OwnerUserID) == nil
	return httpkit.Detail(updated, updated.ETag), nil
}

func (s *API) deleteSavedView(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	existing, err := loadEditableSavedView(r, p, s.Access.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := savedviews.Delete(r.Context(), s.Access.Pool, existing.ID, existing.ETag); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, nil
}
