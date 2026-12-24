package access

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

type recordedQuery struct {
	sql  string
	args []any
}

type fakeRows struct {
	pgx.Rows
	data   [][]any
	index  int
	closed bool
	err    error
}

func (r *fakeRows) Close()                                       { r.closed = true }
func (r *fakeRows) Err() error                                   { return r.err }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeRows) Values() ([]any, error)                       { return r.data[r.index-1], nil }
func (r *fakeRows) Next() bool {
	if r.closed || r.index >= len(r.data) {
		return false
	}
	r.index++
	return true
}
func (r *fakeRows) Scan(dest ...any) error {
	row := r.data[r.index-1]
	for i, d := range dest {
		switch target := d.(type) {
		case *string:
			*target = row[i].(string)
		case **string:
			if row[i] == nil {
				*target = nil
			} else {
				v := row[i].(string)
				*target = &v
			}
		default:
			return errors.New("unsupported scan target")
		}
	}
	return nil
}

type fakePlanTx struct {
	pgx.Tx
	queries  []recordedQuery
	execs    []recordedQuery
	rowCalls int
	onQuery  func(sql string, args []any) (pgx.Rows, error)
	onExec   func(sql string, args []any) (pgconn.CommandTag, error)
}

func (f *fakePlanTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.queries = append(f.queries, recordedQuery{sql: sql, args: args})
	if f.onQuery != nil {
		return f.onQuery(sql, args)
	}
	return &fakeRows{}, nil
}

func (f *fakePlanTx) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	f.rowCalls++
	return fakeErrorRow{err: errors.New("unexpected QueryRow call")}
}

func (f *fakePlanTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execs = append(f.execs, recordedQuery{sql: sql, args: args})
	if f.onExec != nil {
		return f.onExec(sql, args)
	}
	return pgconn.CommandTag{}, nil
}

type fakeErrorRow struct{ err error }

func (r fakeErrorRow) Scan(...any) error { return r.err }

func TestWritePlanResolveBatchesByTable(t *testing.T) {
	t.Parallel()

	k1, k2, kMissing := uuid.NewString(), uuid.NewString(), uuid.NewString()
	r1 := uuid.NewString()
	u1 := uuid.NewString()
	projA, projB := uuid.NewString(), uuid.NewString()

	// Intentionally pass unsorted IDs, a duplicate (Row + ProjectRow), a missing row,
	// a second project-owned table, and a non-project-owned table.
	plan := ProjectRow("api_keys", k2).
		And(Row("api_keys", k1)).
		And(ProjectRow("api_keys", k1)).
		And(ProjectRow("api_keys", kMissing)).
		And(ProjectRow("routes", r1)).
		And(Row("users", u1))

	db := &fakePlanTx{
		onQuery: func(sql string, _ []any) (pgx.Rows, error) {
			switch {
			case strings.Contains(sql, `"olp"."api_keys"`):
				return &fakeRows{data: [][]any{
					{k1, projA},
					{k2, nil},
				}}, nil
			case strings.Contains(sql, `"olp"."routes"`):
				return &fakeRows{data: [][]any{
					{r1, projB},
				}}, nil
			default:
				t.Fatalf("unexpected resolve query: %s", sql)
				return nil, nil
			}
		},
	}

	owners, err := plan.resolve(t.Context(), db)
	if err != nil {
		t.Fatalf("resolve returned error: %v", err)
	}
	// Expect exactly 2 queries: 1 for api_keys, 1 for routes, 0 for users.
	if len(db.queries) != 2 {
		t.Fatalf("expected 2 batched resolve queries, got %d: %+v", len(db.queries), db.queries)
	}
	if !strings.Contains(db.queries[0].sql, `"olp"."api_keys"`) || !strings.Contains(db.queries[0].sql, "ANY($1::uuid[])") {
		t.Fatalf("unexpected first resolve query: %s", db.queries[0].sql)
	}
	if !strings.Contains(db.queries[1].sql, `"olp"."routes"`) || !strings.Contains(db.queries[1].sql, "ANY($1::uuid[])") {
		t.Fatalf("unexpected second resolve query: %s", db.queries[1].sql)
	}
	if db.rowCalls != 0 {
		t.Fatalf("expected 0 QueryRow calls, got %d", db.rowCalls)
	}

	gotByKey := make(map[string]owner, len(owners))
	for _, o := range owners {
		gotByKey[string(o.target.table)+":"+o.target.id] = o
	}
	if len(owners) != 5 {
		t.Fatalf("expected 5 deduplicated owners, got %d", len(owners))
	}
	if got := gotByKey["api_keys:"+k1]; !got.target.projectOwned || ptr.Value(got.project) != projA {
		t.Fatalf("expected k1 projectOwned=true project=%s, got %+v", projA, got)
	}
	if got := gotByKey["api_keys:"+k2]; !got.target.projectOwned || got.project != nil {
		t.Fatalf("expected k2 installation-scoped nil project, got %+v", got)
	}
	if got := gotByKey["api_keys:"+kMissing]; !got.target.projectOwned || got.project != nil {
		t.Fatalf("expected missing row nil project, got %+v", got)
	}
	if got := gotByKey["routes:"+r1]; !got.target.projectOwned || ptr.Value(got.project) != projB {
		t.Fatalf("expected r1 project=%s, got %+v", projB, got)
	}
	if got := gotByKey["users:"+u1]; got.target.projectOwned || got.project != nil {
		t.Fatalf("expected u1 non-projectOwned nil project, got %+v", got)
	}
}

func TestWritePlanResolveRejectsInvalidUUID(t *testing.T) {
	t.Parallel()
	db := &fakePlanTx{}
	_, err := ProjectRow("api_keys", "not-a-uuid").resolve(t.Context(), db)
	p, ok := httpkit.ProblemFor(err)
	if !ok || p.Status != http.StatusUnprocessableEntity || p.Code != "validation_failed" {
		t.Fatalf("expected 422 validation_failed problem, got %v", err)
	}
	if len(db.queries) != 0 {
		t.Fatalf("expected 0 queries on invalid UUID, got %d", len(db.queries))
	}
}

func TestWritePlanAcquireBatchesAndDetectsProjectConflict(t *testing.T) {
	t.Parallel()

	k1, k2, kMissing := uuid.NewString(), uuid.NewString(), uuid.NewString()
	u1 := uuid.NewString()
	projA, projB := uuid.NewString(), uuid.NewString()

	sortedKeys := []string{k1, k2, kMissing}
	slices.Sort(sortedKeys)

	t.Run("deterministic ORDER BY id FOR UPDATE and missing rows", func(t *testing.T) {
		plan := ProjectRow("api_keys", sortedKeys[2]).
			And(ProjectRow("api_keys", sortedKeys[0])).
			And(ProjectRow("api_keys", sortedKeys[1])).
			And(Row("users", u1))

		owners := []owner{
			{target: row{table: "api_keys", id: sortedKeys[0], projectOwned: true}, project: &projA},
			{target: row{table: "api_keys", id: sortedKeys[1], projectOwned: true}, project: nil},
			{target: row{table: "api_keys", id: sortedKeys[2], projectOwned: true}, project: &projA},
			{target: row{table: "users", id: u1, projectOwned: false}},
		}

		tx := &fakePlanTx{
			onQuery: func(sql string, _ []any) (pgx.Rows, error) {
				if strings.Contains(sql, `"olp"."api_keys"`) {
					// sortedKeys[2] is missing; sortedKeys[0] and [1] match resolved projects.
					return &fakeRows{data: [][]any{
						{sortedKeys[0], projA},
						{sortedKeys[1], nil},
					}}, nil
				}
				return &fakeRows{data: [][]any{{u1, nil}}}, nil
			},
		}

		if err := plan.acquire(t.Context(), tx, owners); err != nil {
			t.Fatalf("acquire returned error: %v", err)
		}
		if len(tx.execs) != 1 || !strings.Contains(tx.execs[0].sql, "pg_advisory_xact_lock") {
			t.Fatalf("expected 1 advisory lock exec, got %+v", tx.execs)
		}
		if len(tx.queries) != 2 {
			t.Fatalf("expected 2 batched row-lock queries (api_keys, users), got %d", len(tx.queries))
		}
		for i, q := range tx.queries {
			if !strings.Contains(q.sql, "WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE") {
				t.Fatalf("query %d missing deterministic ORDER BY id FOR UPDATE: %s", i, q.sql)
			}
		}
		if !strings.Contains(tx.queries[0].sql, "project_id::text") {
			t.Fatalf("expected api_keys query to select project_id::text: %s", tx.queries[0].sql)
		}
		if !strings.Contains(tx.queries[1].sql, "NULL::text") {
			t.Fatalf("expected users query to select NULL::text: %s", tx.queries[1].sql)
		}
		gotIDs := tx.queries[0].args[0].([]string)
		if !slices.Equal(gotIDs, sortedKeys) {
			t.Fatalf("expected sorted IDs %v, got %v", sortedKeys, gotIDs)
		}
	})

	t.Run("management_write_busy when project changes between resolve and acquire", func(t *testing.T) {
		cases := []struct {
			name     string
			resolved *string
			current  any
		}{
			{"project changed to another project", &projA, projB},
			{"project changed to nil", &projA, nil},
			{"nil changed to project", nil, projA},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				plan := ProjectRow("api_keys", k1)
				owners := []owner{{target: row{table: "api_keys", id: k1, projectOwned: true}, project: tc.resolved}}
				tx := &fakePlanTx{
					onQuery: func(_ string, _ []any) (pgx.Rows, error) {
						return &fakeRows{data: [][]any{{k1, tc.current}}}, nil
					},
				}
				err := plan.acquire(t.Context(), tx, owners)
				p, ok := httpkit.ProblemFor(err)
				if !ok || p.Status != http.StatusServiceUnavailable || p.Code != "management_write_busy" {
					t.Fatalf("expected 503 management_write_busy, got %v", err)
				}
			})
		}
	})

	t.Run("non-projectOwned row in same table does not false-conflict", func(t *testing.T) {
		plan := Row("api_keys", sortedKeys[0]).And(ProjectRow("api_keys", sortedKeys[1]))
		owners := []owner{
			{target: row{table: "api_keys", id: sortedKeys[0], projectOwned: false}, project: nil},
			{target: row{table: "api_keys", id: sortedKeys[1], projectOwned: true}, project: &projA},
		}
		tx := &fakePlanTx{
			onQuery: func(_ string, _ []any) (pgx.Rows, error) {
				return &fakeRows{data: [][]any{
					{sortedKeys[0], projB},
					{sortedKeys[1], projA},
				}}, nil
			},
		}
		if err := plan.acquire(t.Context(), tx, owners); err != nil {
			t.Fatalf("expected no error for non-projectOwned row, got %v", err)
		}
	})
}

func TestAuditBatch(t *testing.T) {
	t.Parallel()
	userID := uuid.NewString()
	projA := uuid.NewString()
	k1, k2 := uuid.NewString(), uuid.NewString()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/api-keys/bulk", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("User-Agent", "curl/8.5.0")

	actor := authz.Principal{User: authz.User{ID: userID}, Kind: "user"}.Actor()

	t.Run("empty items is a no-op", func(t *testing.T) {
		tx := &fakePlanTx{}
		if err := AuditBatch(t.Context(), tx, req, actor, nil); err != nil {
			t.Fatalf("AuditBatch(nil) returned %v", err)
		}
		if len(tx.execs) != 0 || tx.rowCalls != 0 {
			t.Fatalf("expected 0 DB calls for empty AuditBatch, got execs=%d rowCalls=%d", len(tx.execs), tx.rowCalls)
		}
	})

	t.Run("inserts project-scoped and installation-scoped items in one exec without fallback query", func(t *testing.T) {
		tx := &fakePlanTx{}
		items := []AuditItem{
			{Action: "api_key.pause", Resource: "api_key", ID: k1, Outcome: "success", ProjectID: &projA},
			{Action: "api_key.pause", Resource: "api_key", ID: k2, Outcome: "success", ProjectID: nil},
		}
		if err := AuditBatch(t.Context(), tx, req, actor, items); err != nil {
			t.Fatalf("AuditBatch returned %v", err)
		}
		if tx.rowCalls != 0 {
			t.Fatalf("expected 0 QueryRow fallback calls for nil project_id, got %d", tx.rowCalls)
		}
		if len(tx.execs) != 1 {
			t.Fatalf("expected 1 batch INSERT exec, got %d", len(tx.execs))
		}
		if !strings.Contains(tx.execs[0].sql, "INSERT INTO olp.audit") || !strings.Contains(tx.execs[0].sql, "unnest(") {
			t.Fatalf("unexpected audit batch SQL: %s", tx.execs[0].sql)
		}
		resourceIDs := tx.execs[0].args[5].([]string)
		if !slices.Equal(resourceIDs, []string{k1, k2}) {
			t.Fatalf("unexpected resource IDs: %v", resourceIDs)
		}
		projectIDs := tx.execs[0].args[9].([]*string)
		if len(projectIDs) != 2 || ptr.Value(projectIDs[0]) != projA || projectIDs[1] != nil {
			t.Fatalf("unexpected project IDs: %+v", projectIDs)
		}
		families := tx.execs[0].args[8].([]string)
		if !slices.Equal(families, []string{"curl", "curl"}) {
			t.Fatalf("unexpected user agent families: %v", families)
		}
	})
}
