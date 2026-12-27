package evals

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

type Server struct {
	access *access.Server
	runner *Runner
}

func New(a *access.Server, generate func(*http.Request, kernel.Member) *kernel.MemberGeneration, log *slog.Logger) *Server {
	runner := NewRunner(GatewayExecutor{Generate: generate}, pgRunStore{q: a.Pool}, log)
	return &Server{access: a, runner: runner}
}

func (s *Server) Register(mux *http.ServeMux) {
	s.access.Route(mux, "GET /api/v1/evals/datasets", s.listDatasets)
	s.access.Route(mux, "POST /api/v1/evals/datasets", s.createDataset, access.MaxBody(64<<10))
	s.access.Route(mux, "GET /api/v1/evals/datasets/{dataset_id}", s.getDataset)
	s.access.Route(mux, "PUT /api/v1/evals/datasets/{dataset_id}", s.updateDataset, access.MaxBody(64<<10))
	s.access.Route(mux, "DELETE /api/v1/evals/datasets/{dataset_id}", s.deleteDataset)

	s.access.Route(mux, "GET /api/v1/evals/datasets/{dataset_id}/items", s.listItems)
	s.access.Route(mux, "POST /api/v1/evals/datasets/{dataset_id}/items", s.createItem, access.MaxBody(256<<10))
	s.access.Route(mux, "PUT /api/v1/evals/datasets/{dataset_id}/items/{item_id}", s.updateItem, access.MaxBody(256<<10))
	s.access.Route(mux, "DELETE /api/v1/evals/datasets/{dataset_id}/items/{item_id}", s.deleteItem)

	s.access.Route(mux, "GET /api/v1/evals/runs", s.listRuns)
	s.access.Route(mux, "POST /api/v1/evals/runs", s.createRun, access.MaxBody(128<<10))
	s.access.Route(mux, "GET /api/v1/evals/runs/{run_id}", s.getRun)
	s.access.Route(mux, "POST /api/v1/evals/runs/{run_id}/cancel", s.cancelRun)
}

func (s *Server) listDatasets(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	projectFilter := r.URL.Query().Get("project_id")
	if projectFilter != "" {
		if !ids.Valid(projectFilter) {
			return httpkit.Reply{}, problem.Invalid("project_id", "Use a valid project UUID.")
		}
		if err := p.Project(&projectFilter, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
	}
	items, err := ListDatasets(r.Context(), s.access.Pool, p.AllProjects, p.ProjectIDs(), projectFilter, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(d Dataset) string { return d.ID }), nil
}

func (s *Server) createDataset(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var in DatasetWrite
	if err := httpwire.DecodeUnique(r, &in, 64<<10); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.Validate(); err != nil {
		return httpkit.Reply{}, problem.Invalid("dataset", err.Error())
	}
	if err := p.Project(&in.ProjectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := s.access.RequireProject(r.Context(), tx, p, &in.ProjectID); err != nil {
		return httpkit.Reply{}, err
	}
	created, err := CreateDataset(r.Context(), tx, p.UserID(), in)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{
		Status:   http.StatusCreated,
		Body:     created,
		ETag:     created.ETag,
		Location: "/api/v1/evals/datasets/" + created.ID,
	}, nil
}

func (s *Server) visibleDataset(r *http.Request, p authz.Principal, write bool) (Dataset, error) {
	id, err := httpkit.IDParam(r, "dataset_id")
	if err != nil {
		return Dataset{}, err
	}
	d, err := LoadDataset(r.Context(), s.access.Pool, id)
	if err != nil {
		return Dataset{}, err
	}
	perm := authz.View
	if write {
		perm = authz.Change
	}
	if err := p.Project(&d.ProjectID, perm); err != nil {
		return Dataset{}, err
	}
	return d, nil
}

func (s *Server) getDataset(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(d, d.ETag), nil
}

func (s *Server) updateDataset(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in DatasetWrite
	if err := httpwire.DecodeUnique(r, &in, 64<<10); err != nil {
		return httpkit.Reply{}, err
	}
	if in.ProjectID == "" {
		in.ProjectID = current.ProjectID
	}
	if err := in.Validate(); err != nil {
		return httpkit.Reply{}, problem.Invalid("dataset", err.Error())
	}
	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	updated, err := UpdateDataset(r.Context(), tx, current, in)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(updated, updated.ETag), nil
}

func (s *Server) deleteDataset(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := DeleteDataset(r.Context(), tx, current.ID); err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, nil
}

func (s *Server) listItems(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := ListDatasetItems(r.Context(), s.access.Pool, d.ID, HardMaxItems)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(map[string]any{"items": items}), nil
}

func (s *Server) createItem(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in DatasetItemWrite
	if err := httpwire.DecodeUnique(r, &in, 256<<10); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.Validate(); err != nil {
		return httpkit.Reply{}, problem.Invalid("item", err.Error())
	}
	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	item, err := CreateDatasetItem(r.Context(), tx, d.ID, in)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusCreated, Body: item}, nil
}

func (s *Server) updateItem(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	itemID, err := httpkit.IDParam(r, "item_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in DatasetItemWrite
	if err := httpwire.DecodeUnique(r, &in, 256<<10); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.Validate(); err != nil {
		return httpkit.Reply{}, problem.Invalid("item", err.Error())
	}
	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	item, err := UpdateDatasetItem(r.Context(), tx, d.ID, itemID, in)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(item), nil
}

func (s *Server) deleteItem(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	itemID, err := httpkit.IDParam(r, "item_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := DeleteDatasetItem(r.Context(), tx, d.ID, itemID); err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, nil
}

func (s *Server) listRuns(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	q := r.URL.Query()
	projectFilter := q.Get("project_id")
	if projectFilter != "" {
		if !ids.Valid(projectFilter) {
			return httpkit.Reply{}, problem.Invalid("project_id", "Use a valid project UUID.")
		}
		if err := p.Project(&projectFilter, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
	}
	promptFilter := q.Get("prompt_id")
	if promptFilter != "" && !ids.Valid(promptFilter) {
		return httpkit.Reply{}, problem.Invalid("prompt_id", "Use a valid prompt UUID.")
	}
	datasetFilter := q.Get("dataset_id")
	if datasetFilter != "" && !ids.Valid(datasetFilter) {
		return httpkit.Reply{}, problem.Invalid("dataset_id", "Use a valid dataset UUID.")
	}
	items, err := ListEvalRuns(r.Context(), s.access.Pool, p.AllProjects, p.ProjectIDs(), projectFilter, promptFilter, datasetFilter, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(run EvalRun) string { return run.ID }), nil
}

func (s *Server) createRun(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if err := p.Authorize(authz.Playground); err != nil {
		return httpkit.Reply{}, err
	}
	var in CreateRunRequest
	if err := httpwire.DecodeUnique(r, &in, 128<<10); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.ValidateAndNormalize(); err != nil {
		return httpkit.Reply{}, problem.Invalid("eval_run", err.Error())
	}

	dataset, err := LoadDataset(r.Context(), s.access.Pool, in.DatasetID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(&dataset.ProjectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}

	pub, err := publications.Load(r.Context(), s.access.Pool, in.PromptID, "prompt", false)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpkit.Reply{}, problem.Fail(404, "not_found", "The requested prompt was not found.")
		}
		return httpkit.Reply{}, err
	}
	if pub.ProjectID != dataset.ProjectID || pub.Retired {
		return httpkit.Reply{}, problem.Invalid("prompt_id", "Prompt must belong to the same project as the dataset and not be retired.")
	}
	rev, err := publications.LoadRevision(r.Context(), s.access.Pool, pub.ID, in.RevisionID)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("revision_id", "Choose a published revision of this prompt.")
	}

	items, err := ListDatasetItems(r.Context(), s.access.Pool, dataset.ID, in.MaxItems)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if len(items) == 0 {
		return httpkit.Reply{}, problem.Invalid("dataset_id", "Dataset must contain at least one item before running an evaluation.")
	}

	run := EvalRun{
		ID:         ids.New(),
		ProjectID:  dataset.ProjectID,
		DatasetID:  dataset.ID,
		PromptID:   pub.ID,
		RevisionID: rev.ID,
		RouteSlug:  in.RouteSlug,
		Graders:    in.Graders,
		MaxItems:   in.MaxItems,
		MaxCostUSD: in.MaxCostUSD,
		Status:     "queued",
		TotalItems: len(items),
		CreatedAt:  time.Now().UTC(),
	}

	tx, err := s.access.Pool.Begin(r.Context())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := InsertEvalRun(r.Context(), tx, run, p.UserID()); err != nil {
		return httpkit.Reply{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return httpkit.Reply{}, err
	}

	s.runner.Start(run, p.UserID(), rev, items)
	return httpkit.Reply{
		Status:   http.StatusCreated,
		Body:     run,
		Location: "/api/v1/evals/runs/" + run.ID,
	}, nil
}

func (s *Server) getRun(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "run_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	run, err := LoadEvalRun(r.Context(), s.access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(&run.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	results, err := ListEvalRunResults(r.Context(), s.access.Pool, run.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(EvalRunDetail{EvalRun: run, Results: results}), nil
}

func (s *Server) cancelRun(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "run_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	run, err := LoadEvalRun(r.Context(), s.access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(&run.ProjectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	s.runner.Cancel(run.ID)
	if run.Status == "queued" || run.Status == "running" {
		now := time.Now().UTC()
		run.Status = "cancelled"
		run.CompletedAt = &now
		_ = UpdateEvalRunProgress(r.Context(), s.access.Pool, run)
	}
	return httpkit.OK(run), nil
}
