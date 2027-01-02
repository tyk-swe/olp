package evals

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

type Server struct {
	access *access.Server
	runner *Runner
}

func New(a *access.Server, generate func(*http.Request, kernel.Member) *kernel.MemberGeneration, log *slog.Logger) *Server {
	runner := NewRunner(GatewayExecutor{Generate: generate}, pgRunStore{pool: a.Pool}, log)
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
	s.access.Route(mux, "POST /api/v1/evals/datasets/{dataset_id}/items/import", s.importItems, access.MaxBody(16<<20))
	s.access.Route(mux, "POST /api/v1/evals/datasets/{dataset_id}/items/from-logs", s.importItemsFromLogs, access.MaxBody(128<<10))
	s.access.Stream(mux, "GET /api/v1/evals/datasets/{dataset_id}/export.jsonl", s.exportItemsJSONL)
	s.access.Route(mux, "PUT /api/v1/evals/datasets/{dataset_id}/items/{item_id}", s.updateItem, access.MaxBody(256<<10))
	s.access.Route(mux, "DELETE /api/v1/evals/datasets/{dataset_id}/items/{item_id}", s.deleteItem)

	s.access.Route(mux, "GET /api/v1/evals/runs", s.listRuns)
	s.access.Route(mux, "POST /api/v1/evals/runs", s.createRun, access.MaxBody(128<<10))
	s.access.Route(mux, "GET /api/v1/evals/runs/{run_id}", s.getRun)
	s.access.Route(mux, "GET /api/v1/evals/runs/{run_id}/diff", s.diffRuns)
	s.access.Stream(mux, "GET /api/v1/evals/runs/{run_id}/export.jsonl", s.exportRunJSONL)
	s.access.Stream(mux, "GET /api/v1/evals/runs/{run_id}/export.csv", s.exportRunCSV)
	s.access.Route(mux, "POST /api/v1/evals/runs/{run_id}/cancel", s.cancelRun)
}

func projectFilterParam(r *http.Request, p authz.Principal) (string, error) {
	projectFilter := r.URL.Query().Get("project_id")
	if projectFilter == "" {
		return "", nil
	}
	if !ids.Valid(projectFilter) {
		return "", problem.Invalid("project_id", "Use a valid project UUID.")
	}
	if err := p.Project(&projectFilter, authz.View); err != nil {
		return "", err
	}
	return projectFilter, nil
}

func parseListQuery(r *http.Request, p authz.Principal) (database.Pagination, string, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return database.Pagination{}, "", err
	}
	projectFilter, err := projectFilterParam(r, p)
	if err != nil {
		return database.Pagination{}, "", err
	}
	return page, projectFilter, nil
}

func decodeDatasetWrite(r *http.Request, defaultProjectID string) (DatasetWrite, error) {
	var in DatasetWrite
	if err := httpwire.DecodeUnique(r, &in, 64<<10); err != nil {
		return DatasetWrite{}, err
	}
	if in.ProjectID == "" {
		in.ProjectID = defaultProjectID
	}
	if err := in.Validate(); err != nil {
		return DatasetWrite{}, problem.Invalid("dataset", err.Error())
	}
	return in, nil
}

func decodeDatasetItemWrite(r *http.Request) (DatasetItemWrite, error) {
	var in DatasetItemWrite
	if err := httpwire.DecodeUnique(r, &in, 256<<10); err != nil {
		return DatasetItemWrite{}, err
	}
	if err := in.Validate(); err != nil {
		return DatasetItemWrite{}, problem.Invalid("item", err.Error())
	}
	return in, nil
}

func (s *Server) listDatasets(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, projectFilter, err := parseListQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := ListDatasets(r.Context(), s.access.Pool, p.AllProjects, p.ProjectIDs(), projectFilter, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(d Dataset) string { return d.ID }), nil
}

func (s *Server) createDataset(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	in, err := decodeDatasetWrite(r, "")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(&in.ProjectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	created, err := database.WithTxValue(r.Context(), s.access.Pool, func(tx pgx.Tx) (Dataset, error) {
		if err := s.access.RequireProject(r.Context(), tx, p, &in.ProjectID); err != nil {
			return Dataset{}, err
		}
		return CreateDataset(r.Context(), tx, p.UserID(), in)
	})
	if err != nil {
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
	in, err := decodeDatasetWrite(r, current.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	updated, err := database.WithTxValue(r.Context(), s.access.Pool, func(tx pgx.Tx) (Dataset, error) {
		return UpdateDataset(r.Context(), tx, current, in)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(updated, updated.ETag), nil
}

func (s *Server) deleteDataset(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := database.WithTx(r.Context(), s.access.Pool, func(tx pgx.Tx) error {
		return DeleteDataset(r.Context(), tx, current.ID)
	}); err != nil {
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

func (s *Server) visibleDatasetItemTarget(r *http.Request, p authz.Principal) (Dataset, string, error) {
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return Dataset{}, "", err
	}
	itemID, err := httpkit.IDParam(r, "item_id")
	if err != nil {
		return Dataset{}, "", err
	}
	return d, itemID, nil
}

func (s *Server) writeDatasetItem(r *http.Request, fn func(pgx.Tx, DatasetItemWrite) (DatasetItem, error)) (DatasetItem, error) {
	in, err := decodeDatasetItemWrite(r)
	if err != nil {
		return DatasetItem{}, err
	}
	return database.WithTxValue(r.Context(), s.access.Pool, func(tx pgx.Tx) (DatasetItem, error) {
		return fn(tx, in)
	})
}

func (s *Server) createItem(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	item, err := s.writeDatasetItem(r, func(tx pgx.Tx, in DatasetItemWrite) (DatasetItem, error) {
		return CreateDatasetItem(r.Context(), tx, d.ID, in)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusCreated, Body: item}, nil
}

func (s *Server) importItems(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil && r.Header.Get("Content-Type") != "" {
		return httpkit.Reply{}, problem.Fail(415, "unsupported_media_type", "Send JSON, JSONL or CSV.")
	}
	var raw []byte
	switch mediaType {
	case "", "application/json":
		var in BulkImportRequest
		if err := httpwire.DecodeUnique(r, &in, 16<<20); err != nil {
			return httpkit.Reply{}, err
		}
		if in.Format != "" {
			format = in.Format
		}
		raw = []byte(in.Content)
	case "application/x-ndjson", "application/jsonl", "application/jsonlines", "text/csv":
		if format == "" {
			format = ImportFormatJSONL
			if mediaType == "text/csv" {
				format = ImportFormatCSV
			}
		}
		raw, err = io.ReadAll(io.LimitReader(r.Body, (16<<20)+1))
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge || len(raw) > 16<<20 {
			return httpkit.Reply{}, problem.Fail(http.StatusRequestEntityTooLarge, "body_too_large", "Import payload exceeds 16 MiB limit.")
		}
		if err != nil {
			return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_body", "Could not read import payload.")
		}
	default:
		return httpkit.Reply{}, problem.Fail(415, "unsupported_media_type", "Send JSON, JSONL or CSV.")
	}

	items, err := ParseBulkItems(format, raw)
	if err != nil {
		return httpkit.Reply{}, err
	}

	res, err := database.WithTxValue(r.Context(), s.access.Pool, func(tx pgx.Tx) (BulkImportResponse, error) {
		created, total, err := CreateDatasetItemsBulk(r.Context(), tx, d.ID, items)
		if err != nil {
			return BulkImportResponse{}, err
		}
		return BulkImportResponse{
			CreatedCount: len(created),
			ItemCount:    total,
			Items:        created,
		}, nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusCreated, Body: res}, nil
}

func (s *Server) exportItemsJSONL(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	d, err := s.visibleDataset(r, p, false)
	if err != nil {
		return err
	}
	// Stream one native JSON object per row. Avoid storing an entire dataset
	// in memory, truncating older datasets, or rounding numeric metadata.
	rows, err := s.access.Pool.Query(r.Context(), `SELECT jsonb_build_object(
        'input',input,'variables',variables,'expected_output',expected_output,'metadata',metadata)::text
        FROM olp.eval_dataset_items WHERE dataset_id=$1 ORDER BY created_at,id`, d.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	filename := "dataset-" + d.ID + ".jsonl"
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Server) importItemsFromLogs(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if err := p.Authorize(authz.ReadPayloads); err != nil {
		return httpkit.Reply{}, err
	}
	d, err := s.visibleDataset(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in ImportFromLogsRequest
	if err := httpwire.DecodeUnique(r, &in, 128<<10); err != nil {
		return httpkit.Reply{}, err
	}
	maxItems := in.MaxItems
	if maxItems == 0 {
		maxItems = DefaultMaxItems
	}
	if maxItems < 1 || maxItems > HardMaxItems {
		return httpkit.Reply{}, problem.Invalid("max_items", fmt.Sprintf("max_items must be between 1 and %d.", HardMaxItems))
	}
	filters, err := in.Filters.ToRequestFilters(p)
	if err != nil {
		return httpkit.Reply{}, err
	}

	// Match the API key ownership checks used by individual payload reads.
	// Even installation-wide operators should never copy an unfiltered
	// mix of other projects' captured content into a project dataset.
	if filters.ProjectID != nil && *filters.ProjectID != d.ProjectID {
		return httpkit.Reply{}, problem.Invalid("project_id", "Choose a dataset in the source project.")
	}
	filters.Projects = reports.OnlyProjects(d.ProjectID)

	remaining := HardMaxItems - d.ItemCount
	if remaining <= 0 {
		return httpkit.Reply{}, problem.Invalid("items", fmt.Sprintf("Dataset already has %d items, reaching the limit of %d.", d.ItemCount, HardMaxItems))
	}
	targetCap := min(maxItems, remaining)

	scanLimit := min(max(targetCap*4, 200), 2000)

	toInsert := make([]DatasetItemWrite, 0, targetCap)
	audits := make([]access.AuditItem, 0, targetCap)
	skipped := 0
	err = reports.VisitCapturedRequests(r.Context(), s.access.Pool, filters, scanLimit, func(row reports.CapturedRequestRow) bool {
		if !row.PayloadAvailable {
			skipped++
			return true
		}
		audits = append(audits, access.AuditItem{Action: "request.payload.read", Resource: "request", ID: row.RequestID, Outcome: "success", ProjectID: &d.ProjectID})
		expected := ""
		if row.Output != nil {
			expected = *row.Output
		}
		meta := map[string]any{
			"source":     "request_log",
			"request_id": row.RequestID,
			"route":      row.Route,
		}
		if row.TraceID != nil && *row.TraceID != "" {
			meta["trace_id"] = *row.TraceID
		}
		candidate := DatasetItemWrite{
			Input:          reports.ExtractInputText(row.Input),
			ExpectedOutput: expected,
			Metadata:       meta,
		}
		if err := candidate.Validate(); err != nil || (candidate.Input == "" && expected == "") {
			skipped++
			return true
		}
		toInsert = append(toInsert, candidate)
		return len(toInsert) < targetCap
	})
	if err != nil {
		return httpkit.Reply{}, err
	}

	res, err := database.WithTxValue(r.Context(), s.access.Pool, func(tx pgx.Tx) (ImportFromLogsResponse, error) {
		if err := access.AuditBatch(r.Context(), tx, r, p.Actor(), audits); err != nil {
			return ImportFromLogsResponse{}, err
		}
		if len(toInsert) == 0 {
			return ImportFromLogsResponse{SkippedCount: skipped, ItemCount: d.ItemCount}, nil
		}
		created, total, err := CreateDatasetItemsBulk(r.Context(), tx, d.ID, toInsert)
		if err != nil {
			return ImportFromLogsResponse{}, err
		}
		return ImportFromLogsResponse{
			CreatedCount: len(created),
			SkippedCount: skipped,
			ItemCount:    total,
		}, nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(res), nil
}

func (s *Server) updateItem(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, itemID, err := s.visibleDatasetItemTarget(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	item, err := s.writeDatasetItem(r, func(tx pgx.Tx, in DatasetItemWrite) (DatasetItem, error) {
		return UpdateDatasetItem(r.Context(), tx, d.ID, itemID, in)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(item), nil
}

func (s *Server) deleteItem(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, itemID, err := s.visibleDatasetItemTarget(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := database.WithTx(r.Context(), s.access.Pool, func(tx pgx.Tx) error {
		return DeleteDatasetItem(r.Context(), tx, d.ID, itemID)
	}); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, nil
}

func (s *Server) listRuns(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, projectFilter, err := parseListQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	q := r.URL.Query()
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

	if err := database.WithTx(r.Context(), s.access.Pool, func(tx pgx.Tx) error {
		return InsertEvalRun(r.Context(), tx, run, p.UserID())
	}); err != nil {
		return httpkit.Reply{}, err
	}

	s.runner.Start(run, p.UserID(), rev, items)
	return httpkit.Reply{
		Status:   http.StatusCreated,
		Body:     run,
		Location: "/api/v1/evals/runs/" + run.ID,
	}, nil
}

func visibleRunByID(ctx context.Context, q database.Queryer, id string, p authz.Principal, write bool) (EvalRun, error) {
	run, err := LoadEvalRun(ctx, q, id)
	if err != nil {
		return EvalRun{}, err
	}
	perm := authz.View
	if write {
		perm = authz.Change
	}
	if err := p.Project(&run.ProjectID, perm); err != nil {
		return EvalRun{}, err
	}
	return run, nil
}

func (s *Server) visibleRun(r *http.Request, p authz.Principal, write bool) (EvalRun, error) {
	id, err := httpkit.IDParam(r, "run_id")
	if err != nil {
		return EvalRun{}, err
	}
	return visibleRunByID(r.Context(), s.access.Pool, id, p, write)
}

func (s *Server) getRun(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	run, err := s.visibleRun(r, p, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	results, err := ListEvalRunResults(r.Context(), s.access.Pool, run.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(EvalRunDetail{EvalRun: run, Results: results}), nil
}

func diffRunsWithQueryer(r *http.Request, q database.Queryer, p authz.Principal) (httpkit.Reply, error) {
	runID, err := httpkit.IDParam(r, "run_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	compareTo := strings.TrimSpace(r.URL.Query().Get("compare_to"))
	if !ids.Valid(compareTo) {
		return httpkit.Reply{}, problem.Invalid("compare_to", "Specify a valid comparison run UUID.")
	}
	statusFilter, err := ParseDiffStatus(r.URL.Query().Get("status"))
	if err != nil {
		return httpkit.Reply{}, err
	}

	baseline, err := visibleRunByID(r.Context(), q, runID, p, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	candidate, err := visibleRunByID(r.Context(), q, compareTo, p, false)
	if err != nil {
		return httpkit.Reply{}, err
	}

	baselineRows, err := ListEvalRunResultsWithInput(r.Context(), q, baseline.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	candidateRows, err := ListEvalRunResultsWithInput(r.Context(), q, candidate.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}

	return httpkit.OK(ComputeRunDiff(baseline, baselineRows, candidate, candidateRows, statusFilter)), nil
}

func (s *Server) diffRuns(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return diffRunsWithQueryer(r, s.access.Pool, p)
}

func exportRunJSONLWithQueryer(w http.ResponseWriter, r *http.Request, q database.Queryer, p authz.Principal) error {
	runID, err := httpkit.IDParam(r, "run_id")
	if err != nil {
		return err
	}
	run, err := visibleRunByID(r.Context(), q, runID, p, false)
	if err != nil {
		return err
	}
	rows, err := q.Query(r.Context(), evalRunResultsWithInputSQL, run.ID)
	if err != nil {
		return err
	}
	defer rows.Close()

	filename := "eval-run-" + run.ID + ".jsonl"
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")

	if err := WriteRunResultsJSONL(w, resultsWithInput(rows)); err != nil {
		return err
	}
	return rows.Err()
}

// resultsWithInput iterates rows of evalRunResultsWithInputSQL. The caller
// still checks rows.Err and closes rows.
func resultsWithInput(rows pgx.Rows) iter.Seq2[EvalRunResultWithInput, error] {
	return func(yield func(EvalRunResultWithInput, error) bool) {
		for rows.Next() {
			res, err := scanEvalRunResultWithInput(rows)
			if !yield(res, err) || err != nil {
				return
			}
		}
	}
}

func (s *Server) exportRunJSONL(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	return exportRunJSONLWithQueryer(w, r, s.access.Pool, p)
}

func exportRunCSVWithQueryer(w http.ResponseWriter, r *http.Request, q database.Queryer, p authz.Principal) error {
	runID, err := httpkit.IDParam(r, "run_id")
	if err != nil {
		return err
	}
	run, err := visibleRunByID(r.Context(), q, runID, p, false)
	if err != nil {
		return err
	}
	rows, err := q.Query(r.Context(), evalRunResultsWithInputSQL, run.ID)
	if err != nil {
		return err
	}
	defer rows.Close()

	filename := "eval-run-" + run.ID + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")

	if err := WriteRunResultsCSV(w, run.Graders, resultsWithInput(rows)); err != nil {
		return err
	}
	return rows.Err()
}

func (s *Server) exportRunCSV(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	return exportRunCSVWithQueryer(w, r, s.access.Pool, p)
}

func (s *Server) cancelRun(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	run, err := s.visibleRun(r, p, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if run.Status == "queued" || run.Status == "running" {
		if err := CancelEvalRun(r.Context(), s.access.Pool, run.ID); err != nil {
			return httpkit.Reply{}, err
		}
		// A run owned by this replica stops at once. Another replica's runner
		// sees the stored status when it next reports progress.
		s.runner.Cancel(run.ID)
		// The run may have finished before the cancellation was written.
		if run, err = LoadEvalRun(r.Context(), s.access.Pool, run.ID); err != nil {
			return httpkit.Reply{}, err
		}
	}
	return httpkit.OK(run), nil
}
