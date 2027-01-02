//go:build integration

package integration_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/evals"
	"github.com/tyk-swe/olp/tests/harness"
)

type evalRunStore struct{ pool *pgxpool.Pool }

func (s evalRunStore) InsertResult(ctx context.Context, res evals.EvalRunResult) error {
	return evals.InsertEvalRunResult(ctx, s.pool, res)
}

func (s evalRunStore) UpdateProgress(ctx context.Context, run evals.EvalRun) (string, error) {
	return evals.UpdateEvalRunProgress(ctx, s.pool, run)
}

type heldEvalExecutor struct{ started, release chan struct{} }

func (e heldEvalExecutor) ExecutePrompt(context.Context, evals.ExecutionInput) (evals.ExecutionOutput, error) {
	e.started <- struct{}{}
	<-e.release
	return evals.ExecutionOutput{}, nil
}

func (heldEvalExecutor) ExecuteText(context.Context, string, string, string, string, string) (evals.ExecutionOutput, error) {
	return evals.ExecutionOutput{}, nil
}

func TestEvalRunCancelledByAnotherReplicaStops(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	datasetID, promptID, revisionID, runID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.eval_datasets(id,project_id,name,etag,created_by) VALUES($1,$2,'cancel',$1,$3)`, datasetID, f.projectID, f.ownerID)
	items := []evals.DatasetItem{{ID: uuid.NewString()}, {ID: uuid.NewString()}, {ID: uuid.NewString()}}
	for _, item := range items {
		mustExec(t, pool, `INSERT INTO olp.eval_dataset_items(id,dataset_id,input) VALUES($1,$2,'hi')`, item.ID, datasetID)
	}
	mustExec(t, pool, `INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES($1,$2,'prompt','cancel','{}',$1,$3)`, promptID, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by)
		VALUES($1,$2,$3,'prompt','{"prompt":{"messages":[]}}',repeat('a',64),$4)`, revisionID, promptID, f.projectID, f.ownerID)
	// A cost bound makes the run execute one item at a time.
	mustExec(t, pool, `INSERT INTO olp.eval_runs(id,project_id,dataset_id,prompt_id,revision_id,route_slug,max_items,max_cost_usd,status,created_by)
		VALUES($1,$2,$3,$4,$5,'usage-fixture',3,1,'queued',$6)`, runID, f.projectID, datasetID, promptID, revisionID, f.ownerID)
	run, err := evals.LoadEvalRun(ctx, pool, runID)
	if err != nil {
		t.Fatal(err)
	}
	storedStatus := func() string {
		t.Helper()
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM olp.eval_runs WHERE id=$1`, runID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	// This server did not start the run, as on a second control replica.
	client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, s *access.Server, _ managementSecurity) {
		evals.New(s, nil, nil).Register(mux)
	})
	executor := heldEvalExecutor{started: make(chan struct{}, len(items)), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(executor.release) })
	t.Cleanup(release)
	done := make(chan evals.EvalRun, 1)
	go func() {
		done <- evals.NewRunner(executor, evalRunStore{pool}, nil).ExecuteRun(ctx, run, f.ownerID, agent.Revision{}, items)
	}()
	<-executor.started

	cancel := "/api/v1/evals/runs/" + runID + "/cancel"
	mustExec(t, pool, `CREATE FUNCTION olp.refuse_cancel() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.status='cancelled' THEN RAISE EXCEPTION 'refused'; END IF; RETURN NEW; END $$`)
	mustExec(t, pool, `CREATE TRIGGER refuse_cancel BEFORE UPDATE ON olp.eval_runs FOR EACH ROW EXECUTE FUNCTION olp.refuse_cancel()`)
	if res := client.call(t, http.MethodPost, cancel, "", ""); res.status < http.StatusInternalServerError {
		t.Fatalf("unsaved cancellation: HTTP %d: %s", res.status, res.body)
	}
	mustExec(t, pool, `DROP TRIGGER refuse_cancel ON olp.eval_runs`)
	expectStatus(t, "cancel", client.call(t, http.MethodPost, cancel, "", ""), http.StatusOK)
	release()

	if final := <-done; final.Status != "cancelled" || final.CompletedItems != 1 {
		t.Fatalf("owner finished as %q after %d items, want cancelled after 1", final.Status, final.CompletedItems)
	}
	if status := storedStatus(); status != "cancelled" {
		t.Fatalf("stored status %q, want cancelled", status)
	}
}
