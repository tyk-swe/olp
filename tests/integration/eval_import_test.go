//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/evals"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestEvalDatasetCuration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, s *access.Server, _ managementSecurity) {
		evals.New(s, nil, nil).Register(mux)
	})
	const base = "/api/v1/evals/datasets"
	created := expectStatus(t, "create dataset", client.call(t, http.MethodPost, base, "", `{"name":"Regression","project_id":"`+f.projectID+`"}`), http.StatusCreated)
	var d evals.Dataset
	if err := json.Unmarshal(created.body, &d); err != nil {
		t.Fatal(err)
	}
	path := base + "/" + d.ID
	expectStatus(t, "malformed CSV", client.call(t, http.MethodPost, path+"/items/import", "", `{"format":"csv","content":"input,variables\nok,{}\ninvalid,["}`), http.StatusUnprocessableEntity)
	expectStatus(t, "valid CSV", client.call(t, http.MethodPost, path+"/items/import", "", `{"format":"csv","content":"input,expected_output\nquestion,answer"}`), http.StatusCreated)
	event := f.event(f.attempt(1))
	record, err := usage.NewAccountingEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, record); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO olp.request_captured_payloads(request_id,input,output,byte_size,expires_at)
        VALUES($1,'{"messages":[{"role":"user","content":"prompt"}]}','redacted',64,now()+interval '1 minute')`, event.RequestID)
	expectStatus(t, "different project", client.call(t, http.MethodPost, path+"/items/from-logs", "", `{"filters":{"project_id":"`+f.ownerID+`"}}`), http.StatusUnprocessableEntity)
	expectStatus(t, "unknown filter", client.call(t, http.MethodPost, path+"/items/from-logs", "", `{"filters":{"typo":true}}`), http.StatusBadRequest)
	expectStatus(t, "import logs", client.call(t, http.MethodPost, path+"/items/from-logs", "", `{"filters":{"route":"usage-fixture"}}`), http.StatusOK)
	var audited int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.audit WHERE action='request.payload.read' AND resource_id=$1 AND project_id=$2`, event.RequestID, f.projectID).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("payload reads audited=%d: %v", audited, err)
	}
	exported := expectStatus(t, "download", client.call(t, http.MethodGet, path+"/export.jsonl", "", ""), http.StatusOK)
	cases, err := evals.ParseBulkItems("jsonl", exported.body)
	if err != nil || len(cases) != 2 || cases[0].Input != "question" || cases[1].Input != "prompt" || cases[1].ExpectedOutput != "redacted" || cases[1].Metadata["request_id"] != event.RequestID {
		t.Fatalf("unexpected export: %s: %v", exported.body, err)
	}
}
