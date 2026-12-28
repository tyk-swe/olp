package adminquery

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type stubRecord struct {
	ID        string `db:"id"`
	ProjectID string `db:"project_id"`
}

const (
	testTable   = "olp.test_items"
	testColumns = "id::text AS id, project_id::text AS project_id"
)

type stubQueryer struct {
	rows   pgx.Rows
	err    error
	called bool
	sql    string
	args   []any
}

func (s *stubQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.called = true
	s.sql = sql
	s.args = args
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

func (s *stubQueryer) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	panic("unexpected QueryRow call")
}

type stubRows struct {
	pgx.Rows
	items   []stubRecord
	idx     int
	rowsErr error
	closed  bool
}

func (r *stubRows) FieldDescriptions() []pgconn.FieldDescription {
	return []pgconn.FieldDescription{
		{Name: "id"},
		{Name: "project_id"},
	}
}

func (r *stubRows) Close()     { r.closed = true }
func (r *stubRows) Err() error { return r.rowsErr }

func (r *stubRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *stubRows) Scan(dest ...any) error {
	item := r.items[r.idx-1]
	*(dest[0].(*string)) = item.ID
	*(dest[1].(*string)) = item.ProjectID
	return nil
}

func TestListProjectScoped(t *testing.T) {
	t.Parallel()

	projectA := "019605f0-0000-7000-8000-00000000000a"
	projectB := "019605f0-0000-7000-8000-00000000000b"
	rec1 := stubRecord{ID: "019605f0-0003-7000-8000-000000000003", ProjectID: projectA}
	rec2 := stubRecord{ID: "019605f0-0002-7000-8000-000000000002", ProjectID: projectA}
	rec3 := stubRecord{ID: "019605f0-0001-7000-8000-000000000001", ProjectID: projectA}

	t.Run("cursor pagination slices limit+1 and passes decoded cursor and project filter", func(t *testing.T) {
		t.Parallel()

		cursorUUID := "019605f0-0009-7000-8000-000000000009"
		rawCursor := base64.RawURLEncoding.EncodeToString([]byte(cursorUUID))
		params := url.Values{
			"limit":      {"2"},
			"cursor":     {rawCursor},
			"project_id": {projectA},
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items?"+params.Encode(), nil)
		principal := authz.Principal{
			AllProjects: false,
			Projects:    map[string]string{projectB: "viewer", projectA: "viewer"},
		}
		rows := &stubRows{items: []stubRecord{rec1, rec2, rec3}}
		db := &stubQueryer{rows: rows}

		reply, err := ListProjectScoped(req, principal, db, testTable, testColumns, func(item stubRecord) string { return item.ID })
		if err != nil {
			t.Fatalf("ListProjectScoped unexpected error: %v", err)
		}
		if !rows.closed {
			t.Fatal("expected rows.Close() to be called")
		}
		if !strings.Contains(db.sql, "SELECT "+testColumns+" FROM "+testTable) {
			t.Fatalf("unexpected SQL: %s", db.sql)
		}
		wantArgs := []any{cursorUUID, false, []string{projectA, projectB}, projectA, 3}
		if !reflect.DeepEqual(db.args, wantArgs) {
			t.Fatalf("query args = %#v, want %#v", db.args, wantArgs)
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("reply status = %d, want %d", reply.Status, http.StatusOK)
		}
		body, ok := reply.Body.(httpkit.ListBody[stubRecord])
		if !ok {
			t.Fatalf("reply body type = %T, want httpkit.ListBody[stubRecord]", reply.Body)
		}
		if !reflect.DeepEqual(body.Items, []stubRecord{rec1, rec2}) {
			t.Fatalf("items = %+v, want [%+v, %+v]", body.Items, rec1, rec2)
		}
		wantNext := base64.RawURLEncoding.EncodeToString([]byte(rec2.ID))
		if body.NextCursor == nil || *body.NextCursor != wantNext {
			t.Fatalf("next_cursor = %v, want %q", body.NextCursor, wantNext)
		}
	})

	t.Run("all projects principal passes AllProjects true and default cursor", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/items?limit=2", nil)
		principal := authz.Principal{AllProjects: true}
		rows := &stubRows{items: []stubRecord{rec1, rec2}}
		db := &stubQueryer{rows: rows}

		reply, err := ListProjectScoped(req, principal, db, testTable, testColumns, func(item stubRecord) string { return item.ID })
		if err != nil {
			t.Fatalf("ListProjectScoped unexpected error: %v", err)
		}
		wantArgs := []any{"ffffffff-ffff-ffff-ffff-ffffffffffff", true, []string{}, "", 3}
		if !reflect.DeepEqual(db.args, wantArgs) {
			t.Fatalf("query args = %#v, want %#v", db.args, wantArgs)
		}
		body := reply.Body.(httpkit.ListBody[stubRecord])
		if len(body.Items) != 2 || body.NextCursor != nil {
			t.Fatalf("body = %+v, want 2 items and nil next_cursor", body)
		}
	})

	t.Run("empty result returns non-nil empty slice", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/items", nil)
		db := &stubQueryer{rows: &stubRows{}}

		reply, err := ListProjectScoped(req, authz.Principal{AllProjects: true}, db, testTable, testColumns, func(item stubRecord) string { return item.ID })
		if err != nil {
			t.Fatalf("ListProjectScoped unexpected error: %v", err)
		}
		body := reply.Body.(httpkit.ListBody[stubRecord])
		if body.Items == nil || len(body.Items) != 0 || body.NextCursor != nil {
			t.Fatalf("body = %+v, want empty non-nil slice and nil next_cursor", body)
		}
	})

	t.Run("invalid page or unauthorized project filter fails before querying", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name       string
			query      string
			principal  authz.Principal
			wantStatus int
			wantCode   string
			wantField  string
		}{
			{
				name:       "invalid limit",
				query:      "limit=0",
				principal:  authz.Principal{AllProjects: true},
				wantStatus: http.StatusUnprocessableEntity,
				wantCode:   "validation_failed",
				wantField:  "limit",
			},
			{
				name:       "invalid cursor",
				query:      "cursor=!!!",
				principal:  authz.Principal{AllProjects: true},
				wantStatus: http.StatusUnprocessableEntity,
				wantCode:   "validation_failed",
				wantField:  "cursor",
			},
			{
				name:       "invalid project_id",
				query:      "project_id=not-a-uuid",
				principal:  authz.Principal{AllProjects: true},
				wantStatus: http.StatusUnprocessableEntity,
				wantCode:   "validation_failed",
				wantField:  "project_id",
			},
			{
				name:       "project_id outside principal scope",
				query:      "project_id=" + projectB,
				principal:  authz.Principal{Projects: map[string]string{projectA: "viewer"}},
				wantStatus: http.StatusNotFound,
				wantCode:   "not_found",
			},
		}

		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/items?"+tc.query, nil)
			db := &stubQueryer{}
			_, err := ListProjectScoped(req, tc.principal, db, testTable, testColumns, func(item stubRecord) string { return item.ID })
			if db.called {
				t.Errorf("%s: expected DB not to be queried", tc.name)
			}
			prob, ok := errors.AsType[*problem.Problem](err)
			if !ok {
				t.Fatalf("%s: err = %v, want *problem.Problem", tc.name, err)
			}
			if prob.Status != tc.wantStatus || prob.Code != tc.wantCode || prob.Field != tc.wantField {
				t.Errorf("%s: problem = %+v, want status=%d code=%q field=%q", tc.name, prob, tc.wantStatus, tc.wantCode, tc.wantField)
			}
		}
	})

	t.Run("propagates database query error", func(t *testing.T) {
		t.Parallel()

		wantErr := errors.New("db unavailable")
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items", nil)
		db := &stubQueryer{err: wantErr}

		_, err := ListProjectScoped(req, authz.Principal{AllProjects: true}, db, testTable, testColumns, func(item stubRecord) string { return item.ID })
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestGetVisible(t *testing.T) {
	t.Parallel()

	itemID := uuid.MustParse("019605f0-0001-7000-8000-000000000001").String()
	projectA := "019605f0-0000-7000-8000-00000000000a"
	projectB := "019605f0-0000-7000-8000-00000000000b"
	rec := stubRecord{ID: itemID, ProjectID: projectA}

	requestWithID := func(param, value string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items/"+value, nil)
		req.SetPathValue(param, value)
		return req
	}

	t.Run("returns visible record for scoped principal", func(t *testing.T) {
		t.Parallel()

		rows := &stubRows{items: []stubRecord{rec}}
		db := &stubQueryer{rows: rows}
		principal := authz.Principal{Projects: map[string]string{projectA: "viewer"}}

		got, err := GetVisible(requestWithID("item_id", itemID), principal, db, "item_id", testTable, testColumns, func(item stubRecord) string { return item.ProjectID })
		if err != nil {
			t.Fatalf("GetVisible unexpected error: %v", err)
		}
		if !rows.closed {
			t.Fatal("expected rows.Close() to be called")
		}
		if got != rec {
			t.Fatalf("got = %+v, want %+v", got, rec)
		}
		wantSQL := "SELECT " + testColumns + " FROM " + testTable + " WHERE id=$1"
		if db.sql != wantSQL {
			t.Fatalf("sql = %q, want %q", db.sql, wantSQL)
		}
		if !reflect.DeepEqual(db.args, []any{itemID}) {
			t.Fatalf("args = %#v, want [%q]", db.args, itemID)
		}
	})

	t.Run("rejects invalid UUID path parameter without querying", func(t *testing.T) {
		t.Parallel()

		db := &stubQueryer{}
		_, err := GetVisible(requestWithID("item_id", "not-a-uuid"), authz.Principal{AllProjects: true}, db, "item_id", testTable, testColumns, func(item stubRecord) string { return item.ProjectID })
		if db.called {
			t.Fatal("expected DB not to be queried on invalid UUID")
		}
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok {
			t.Fatalf("err = %v, want *problem.Problem", err)
		}
		if prob.Status != http.StatusBadRequest || prob.Code != "invalid_identifier" {
			t.Fatalf("problem = %+v, want 400 invalid_identifier", prob)
		}
	})

	t.Run("propagates pgx.ErrNoRows when record does not exist", func(t *testing.T) {
		t.Parallel()

		db := &stubQueryer{rows: &stubRows{}}
		_, err := GetVisible(requestWithID("item_id", itemID), authz.Principal{AllProjects: true}, db, "item_id", testTable, testColumns, func(item stubRecord) string { return item.ProjectID })
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want pgx.ErrNoRows", err)
		}
	})

	t.Run("denies access when authz.View fails for record project", func(t *testing.T) {
		t.Parallel()

		db := &stubQueryer{rows: &stubRows{items: []stubRecord{rec}}}
		principal := authz.Principal{Projects: map[string]string{projectB: "viewer"}}

		got, err := GetVisible(requestWithID("item_id", itemID), principal, db, "item_id", testTable, testColumns, func(item stubRecord) string { return item.ProjectID })
		if got != (stubRecord{}) {
			t.Fatalf("got = %+v, want zero value on authz denial", got)
		}
		if !errors.Is(err, problem.NotFound) {
			t.Fatalf("err = %v, want problem.NotFound", err)
		}
	})

	t.Run("propagates database query error", func(t *testing.T) {
		t.Parallel()

		wantErr := errors.New("connection reset")
		db := &stubQueryer{err: wantErr}

		_, err := GetVisible(requestWithID("item_id", itemID), authz.Principal{AllProjects: true}, db, "item_id", testTable, testColumns, func(item stubRecord) string { return item.ProjectID })
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}
