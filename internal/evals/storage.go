package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
)

func LoadDataset(ctx context.Context, q database.Queryer, id string) (Dataset, error) {
	var d Dataset
	err := q.QueryRow(ctx, `
		SELECT d.id::text, d.project_id::text, d.name, d.description, d.etag::text,
		       (SELECT count(*)::int FROM olp.eval_dataset_items i WHERE i.dataset_id = d.id),
		       d.created_at, d.updated_at
		FROM olp.eval_datasets d
		WHERE d.id = $1`, id,
	).Scan(&d.ID, &d.ProjectID, &d.Name, &d.Description, &d.ETag, &d.ItemCount, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, problem.Fail(404, "not_found", "The requested dataset was not found.")
	}
	return d, err
}

func ListDatasets(ctx context.Context, q database.Queryer, allProjects bool, projectIDs []string, filterProject string, before string, limit int) ([]Dataset, error) {
	rows, err := q.Query(ctx, `
		SELECT d.id::text, d.project_id::text, d.name, d.description, d.etag::text,
		       (SELECT count(*)::int FROM olp.eval_dataset_items i WHERE i.dataset_id = d.id),
		       d.created_at, d.updated_at
		FROM olp.eval_datasets d
		WHERE d.id < $1
		  AND ($2 OR d.project_id = ANY($3::uuid[]))
		  AND ($4::uuid IS NULL OR d.project_id = $4)
		ORDER BY d.id DESC
		LIMIT $5`, before, allProjects, projectIDs, ptr.NonZero(filterProject), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Dataset{}
	for rows.Next() {
		var d Dataset
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.Name, &d.Description, &d.ETag, &d.ItemCount, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func CreateDataset(ctx context.Context, tx pgx.Tx, actor string, in DatasetWrite) (Dataset, error) {
	id := ids.New()
	etag := ids.New()
	now := time.Now().UTC()
	_, err := tx.Exec(ctx, `
		INSERT INTO olp.eval_datasets(id, project_id, name, description, etag, created_by, created_at, updated_at)
		VALUES($1, $2, $3, $4, $5, $6, $7, $7)`,
		id, in.ProjectID, strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), etag, actor, now,
	)
	if err != nil {
		if database.IsUniqueViolation(err) {
			return Dataset{}, problem.Fail(409, "dataset_exists", "Choose an unused dataset name in this project.")
		}
		return Dataset{}, err
	}
	return Dataset{
		ID:          id,
		ProjectID:   in.ProjectID,
		Name:        strings.TrimSpace(in.Name),
		Description: strings.TrimSpace(in.Description),
		ETag:        etag,
		ItemCount:   0,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

func UpdateDataset(ctx context.Context, tx pgx.Tx, current Dataset, in DatasetWrite) (Dataset, error) {
	if current.ProjectID != in.ProjectID {
		return Dataset{}, problem.Fail(409, "dataset_immutable", "Dataset project ownership cannot be changed.")
	}
	etag := ids.New()
	now := time.Now().UTC()
	name := strings.TrimSpace(in.Name)
	desc := strings.TrimSpace(in.Description)
	_, err := tx.Exec(ctx, `UPDATE olp.eval_datasets SET name=$2, description=$3, etag=$4, updated_at=$5 WHERE id=$1`,
		current.ID, name, desc, etag, now,
	)
	if err != nil {
		if database.IsUniqueViolation(err) {
			return Dataset{}, problem.Fail(409, "dataset_exists", "Choose an unused dataset name in this project.")
		}
		return Dataset{}, err
	}
	current.Name = name
	current.Description = desc
	current.ETag = etag
	current.UpdatedAt = now
	return current, nil
}

func DeleteDataset(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM olp.eval_datasets WHERE id=$1`, id)
	return err
}

func ListDatasetItems(ctx context.Context, q database.Queryer, datasetID string, limit int) ([]DatasetItem, error) {
	if limit <= 0 || limit > HardMaxItems {
		limit = HardMaxItems
	}
	rows, err := q.Query(ctx, `
		SELECT id::text, dataset_id::text, input, variables, expected_output, metadata, created_at, updated_at
		FROM olp.eval_dataset_items
		WHERE dataset_id = $1
		ORDER BY created_at ASC, id ASC
		LIMIT $2`, datasetID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DatasetItem{}
	for rows.Next() {
		var item DatasetItem
		var varsRaw, metaRaw []byte
		if err := rows.Scan(&item.ID, &item.DatasetID, &item.Input, &varsRaw, &item.ExpectedOutput, &metaRaw, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		item.Variables = map[string]json.RawMessage{}
		if len(varsRaw) > 0 {
			_ = json.Unmarshal(varsRaw, &item.Variables)
		}
		item.Metadata = map[string]any{}
		if len(metaRaw) > 0 {
			_ = json.Unmarshal(metaRaw, &item.Metadata)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func encodeDatasetItemMaps(in DatasetItemWrite) (map[string]json.RawMessage, map[string]any, []byte, []byte, error) {
	vars := in.Variables
	if vars == nil {
		vars = map[string]json.RawMessage{}
	}
	meta := in.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	varsJSON, err := json.Marshal(vars)
	if err != nil {
		return nil, nil, nil, nil, problem.Invalid("variables", "Variables must be a valid JSON object.")
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return nil, nil, nil, nil, problem.Invalid("metadata", "Metadata must be a valid JSON object.")
	}
	return vars, meta, varsJSON, metaJSON, nil
}

func CreateDatasetItem(ctx context.Context, tx pgx.Tx, datasetID string, in DatasetItemWrite) (DatasetItem, error) {
	created, _, err := CreateDatasetItemsBulk(ctx, tx, datasetID, []DatasetItemWrite{in})
	if err != nil {
		return DatasetItem{}, err
	}
	return created[0], nil
}

// CreateDatasetItemsBulk atomically inserts multiple dataset items inside tx,
// locking the dataset row to enforce HardMaxItems without partial writes.
func CreateDatasetItemsBulk(ctx context.Context, tx pgx.Tx, datasetID string, items []DatasetItemWrite) ([]DatasetItem, int, error) {
	var lockedID string
	err := tx.QueryRow(ctx, `SELECT id::text FROM olp.eval_datasets WHERE id = $1 FOR UPDATE`, datasetID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, problem.Fail(404, "not_found", "The requested dataset was not found.")
	}
	if err != nil {
		return nil, 0, err
	}
	var existing int
	if err := tx.QueryRow(ctx, `SELECT count(*)::int FROM olp.eval_dataset_items WHERE dataset_id = $1`, datasetID).Scan(&existing); err != nil {
		return nil, 0, err
	}
	if existing+len(items) > HardMaxItems {
		return nil, existing, problem.Invalid("items", fmt.Sprintf("Adding %d item(s) would bring the dataset to %d items, exceeding the limit of %d.", len(items), existing+len(items), HardMaxItems))
	}
	if len(items) == 0 {
		return []DatasetItem{}, existing, nil
	}

	now := time.Now().UTC()
	n := len(items)
	itemIDs := make([]string, n)
	inputs := make([]string, n)
	varsJSONs := make([][]byte, n)
	expectedOutputs := make([]string, n)
	metaJSONs := make([][]byte, n)
	created := make([]DatasetItem, n)

	for i, in := range items {
		vars, meta, varsJSON, metaJSON, err := encodeDatasetItemMaps(in)
		if err != nil {
			return nil, existing, err
		}
		id := ids.New()
		itemIDs[i] = id
		inputs[i] = in.Input
		varsJSONs[i] = varsJSON
		expectedOutputs[i] = in.ExpectedOutput
		metaJSONs[i] = metaJSON
		created[i] = DatasetItem{
			ID:             id,
			DatasetID:      datasetID,
			Input:          in.Input,
			Variables:      vars,
			ExpectedOutput: in.ExpectedOutput,
			Metadata:       meta,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO olp.eval_dataset_items(dataset_id, id, input, variables, expected_output, metadata, created_at, updated_at)
		SELECT $1::uuid, u.id, u.input, u.variables, u.expected_output, u.metadata, $7::timestamptz, $7::timestamptz
		FROM unnest($2::uuid[], $3::text[], $4::jsonb[], $5::text[], $6::jsonb[])
			AS u(id, input, variables, expected_output, metadata)`,
		datasetID, itemIDs, inputs, varsJSONs, expectedOutputs, metaJSONs, now,
	)
	if err != nil {
		return nil, existing, err
	}
	return created, existing + len(created), nil
}

func UpdateDatasetItem(ctx context.Context, tx pgx.Tx, datasetID, itemID string, in DatasetItemWrite) (DatasetItem, error) {
	now := time.Now().UTC()
	vars, meta, varsJSON, metaJSON, err := encodeDatasetItemMaps(in)
	if err != nil {
		return DatasetItem{}, err
	}
	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		UPDATE olp.eval_dataset_items
		SET input=$3, variables=$4, expected_output=$5, metadata=$6, updated_at=$7
		WHERE dataset_id=$1 AND id=$2
		RETURNING created_at`,
		datasetID, itemID, in.Input, varsJSON, in.ExpectedOutput, metaJSON, now,
	).Scan(&createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DatasetItem{}, problem.Fail(404, "not_found", "The requested dataset item was not found.")
	}
	if err != nil {
		return DatasetItem{}, err
	}
	return DatasetItem{
		ID:             itemID,
		DatasetID:      datasetID,
		Input:          in.Input,
		Variables:      vars,
		ExpectedOutput: in.ExpectedOutput,
		Metadata:       meta,
		CreatedAt:      createdAt,
		UpdatedAt:      now,
	}, nil
}

func DeleteDatasetItem(ctx context.Context, tx pgx.Tx, datasetID, itemID string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM olp.eval_dataset_items WHERE dataset_id=$1 AND id=$2`, datasetID, itemID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return problem.Fail(404, "not_found", "The requested dataset item was not found.")
	}
	return nil
}

func InsertEvalRun(ctx context.Context, tx pgx.Tx, run EvalRun, actor string) error {
	gradersJSON, err := json.Marshal(run.Graders)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO olp.eval_runs(
			id, project_id, dataset_id, prompt_id, revision_id, route_slug, graders,
			max_items, max_cost_usd, status, total_items, created_by, created_at
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		run.ID, run.ProjectID, run.DatasetID, run.PromptID, run.RevisionID, run.RouteSlug,
		gradersJSON, run.MaxItems, run.MaxCostUSD, run.Status, run.TotalItems, actor, run.CreatedAt,
	)
	return err
}

func LoadEvalRun(ctx context.Context, q database.Queryer, runID string) (EvalRun, error) {
	var run EvalRun
	var gradersRaw []byte
	err := q.QueryRow(ctx, `
		SELECT id::text, project_id::text, dataset_id::text, prompt_id::text, revision_id::text,
		       route_slug, graders, max_items, max_cost_usd::float8, status,
		       total_items, completed_items, passed_items, failed_items, error_items,
		       estimated_cost_usd::float8, mean_latency_ms, error_message,
		       created_at, started_at, completed_at
		FROM olp.eval_runs
		WHERE id = $1`, runID,
	).Scan(
		&run.ID, &run.ProjectID, &run.DatasetID, &run.PromptID, &run.RevisionID,
		&run.RouteSlug, &gradersRaw, &run.MaxItems, &run.MaxCostUSD, &run.Status,
		&run.TotalItems, &run.CompletedItems, &run.PassedItems, &run.FailedItems, &run.ErrorItems,
		&run.EstimatedCostUSD, &run.MeanLatencyMS, &run.ErrorMessage,
		&run.CreatedAt, &run.StartedAt, &run.CompletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return run, problem.Fail(404, "not_found", "The requested evaluation run was not found.")
	}
	if err != nil {
		return run, err
	}
	run.Graders = []GraderConfig{}
	if len(gradersRaw) > 0 {
		_ = json.Unmarshal(gradersRaw, &run.Graders)
	}
	return run, nil
}

func ListEvalRuns(ctx context.Context, q database.Queryer, allProjects bool, projectIDs []string, filterProject, filterPrompt, filterDataset string, before string, limit int) ([]EvalRun, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text, project_id::text, dataset_id::text, prompt_id::text, revision_id::text,
		       route_slug, graders, max_items, max_cost_usd::float8, status,
		       total_items, completed_items, passed_items, failed_items, error_items,
		       estimated_cost_usd::float8, mean_latency_ms, error_message,
		       created_at, started_at, completed_at
		FROM olp.eval_runs
		WHERE id < $1
		  AND ($2 OR project_id = ANY($3::uuid[]))
		  AND ($4::uuid IS NULL OR project_id = $4)
		  AND ($5::uuid IS NULL OR prompt_id = $5)
		  AND ($6::uuid IS NULL OR dataset_id = $6)
		ORDER BY id DESC
		LIMIT $7`, before, allProjects, projectIDs, ptr.NonZero(filterProject), ptr.NonZero(filterPrompt), ptr.NonZero(filterDataset), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []EvalRun{}
	for rows.Next() {
		var run EvalRun
		var gradersRaw []byte
		if err := rows.Scan(
			&run.ID, &run.ProjectID, &run.DatasetID, &run.PromptID, &run.RevisionID,
			&run.RouteSlug, &gradersRaw, &run.MaxItems, &run.MaxCostUSD, &run.Status,
			&run.TotalItems, &run.CompletedItems, &run.PassedItems, &run.FailedItems, &run.ErrorItems,
			&run.EstimatedCostUSD, &run.MeanLatencyMS, &run.ErrorMessage,
			&run.CreatedAt, &run.StartedAt, &run.CompletedAt,
		); err != nil {
			return nil, err
		}
		run.Graders = []GraderConfig{}
		if len(gradersRaw) > 0 {
			_ = json.Unmarshal(gradersRaw, &run.Graders)
		}
		items = append(items, run)
	}
	return items, rows.Err()
}

func ListEvalRunResults(ctx context.Context, q database.Queryer, runID string) ([]EvalRunResult, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text, run_id::text, item_id::text, status, output_text, expected_output,
		       latency_ms, estimated_cost_usd::float8, grader_results, error_message, created_at
		FROM olp.eval_run_results
		WHERE run_id = $1
		ORDER BY created_at ASC, id ASC`, runID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []EvalRunResult{}
	for rows.Next() {
		var res EvalRunResult
		var gradersRaw []byte
		if err := rows.Scan(
			&res.ID, &res.RunID, &res.ItemID, &res.Status, &res.OutputText, &res.ExpectedOutput,
			&res.LatencyMS, &res.EstimatedCostUSD, &gradersRaw, &res.ErrorMessage, &res.CreatedAt,
		); err != nil {
			return nil, err
		}
		res.GraderResults = []GraderResult{}
		if len(gradersRaw) > 0 {
			_ = json.Unmarshal(gradersRaw, &res.GraderResults)
		}
		items = append(items, res)
	}
	return items, rows.Err()
}

const evalRunResultsWithInputSQL = `
		SELECT r.id::text, r.run_id::text, r.item_id::text, r.status, r.output_text, r.expected_output,
		       r.latency_ms, r.estimated_cost_usd::float8, r.grader_results, r.error_message, r.created_at,
		       COALESCE(i.input, '')
		FROM olp.eval_run_results r
		LEFT JOIN olp.eval_dataset_items i ON i.id = r.item_id
		WHERE r.run_id = $1
		ORDER BY r.created_at ASC, r.id ASC`

func scanEvalRunResultWithInput(rows pgx.Rows) (EvalRunResultWithInput, error) {
	var res EvalRunResultWithInput
	var gradersRaw []byte
	if err := rows.Scan(
		&res.ID, &res.RunID, &res.ItemID, &res.Status, &res.OutputText, &res.ExpectedOutput,
		&res.LatencyMS, &res.EstimatedCostUSD, &gradersRaw, &res.ErrorMessage, &res.CreatedAt,
		&res.Input,
	); err != nil {
		return EvalRunResultWithInput{}, err
	}
	res.GraderResults = []GraderResult{}
	if len(gradersRaw) > 0 {
		_ = json.Unmarshal(gradersRaw, &res.GraderResults)
	}
	return res, nil
}

func ListEvalRunResultsWithInput(ctx context.Context, q database.Queryer, runID string) ([]EvalRunResultWithInput, error) {
	rows, err := q.Query(ctx, evalRunResultsWithInputSQL, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []EvalRunResultWithInput{}
	for rows.Next() {
		res, err := scanEvalRunResultWithInput(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, res)
	}
	return items, rows.Err()
}

type pgxExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func InsertEvalRunResult(ctx context.Context, q pgxExecer, res EvalRunResult) error {
	gradersJSON, err := json.Marshal(res.GraderResults)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `
		INSERT INTO olp.eval_run_results(
			id, run_id, item_id, status, output_text, expected_output,
			latency_ms, estimated_cost_usd, grader_results, error_message, created_at
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		res.ID, res.RunID, res.ItemID, res.Status, res.OutputText, res.ExpectedOutput,
		res.LatencyMS, res.EstimatedCostUSD, gradersJSON, res.ErrorMessage, res.CreatedAt,
	)
	return err
}

// UpdateEvalRunProgress persists the runner's state and returns the stored
// status. A recorded cancellation is kept, because any replica may write it
// while the owning runner is still reporting progress.
func UpdateEvalRunProgress(ctx context.Context, q database.Queryer, run EvalRun) (string, error) {
	var status string
	err := q.QueryRow(ctx, `
		UPDATE olp.eval_runs
		SET status=CASE WHEN status='cancelled' THEN status ELSE $2 END,
		    total_items=$3, completed_items=$4, passed_items=$5, failed_items=$6,
		    error_items=$7, estimated_cost_usd=$8, mean_latency_ms=$9, error_message=$10,
		    started_at=CASE WHEN status='cancelled' THEN started_at ELSE $11 END,
		    completed_at=CASE WHEN status='cancelled' THEN completed_at ELSE $12 END
		WHERE id=$1
		RETURNING status`,
		run.ID, run.Status, run.TotalItems, run.CompletedItems, run.PassedItems, run.FailedItems,
		run.ErrorItems, run.EstimatedCostUSD, run.MeanLatencyMS, run.ErrorMessage,
		run.StartedAt, run.CompletedAt,
	).Scan(&status)
	return status, err
}

// CancelEvalRun records the cancellation of a queued or running run.
func CancelEvalRun(ctx context.Context, q pgxExecer, runID string) error {
	_, err := q.Exec(ctx, `UPDATE olp.eval_runs SET status='cancelled', completed_at=now()
		WHERE id=$1 AND status IN ('queued', 'running')`, runID)
	return err
}
