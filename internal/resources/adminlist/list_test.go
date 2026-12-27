package adminlist

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestNonemptyString(t *testing.T) {
	t.Parallel()
	if got := NonemptyString(""); got != nil {
		t.Fatalf("NonemptyString(\"\") = %v, want nil", got)
	}
	got := NonemptyString("running")
	if got == nil || *got != "running" {
		t.Fatalf("NonemptyString(\"running\") = %v, want pointer to \"running\"", got)
	}
}

func TestParseQuery(t *testing.T) {
	t.Parallel()
	apiKeyID := uuid.New()
	providerID := uuid.New()
	cursorID := uuid.New()
	cursorTime := time.Date(2026, 4, 2, 12, 0, 0, 123456789, time.UTC)
	projectID := uuid.NewString()
	principal := authz.Principal{
		AllProjects: false,
		Projects:    map[string]string{projectID: "viewer"},
	}

	params := url.Values{
		"api_key_id":  {apiKeyID.String()},
		"provider_id": {providerID.String()},
		"route":       {"my-route"},
		"state":       {"running"},
		"limit":       {"25"},
		"cursor":      {httpkit.FormatTimeUUIDCursor(cursorTime, cursorID.String())},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/resources?"+params.Encode(), nil)
	got, err := ParseQuery(req, principal)
	if err != nil {
		t.Fatalf("ParseQuery valid request failed: %v", err)
	}
	if got.Filters.AllProjects {
		t.Fatalf("AllProjects = true, want false")
	}
	if !reflect.DeepEqual(got.Filters.Projects, []string{projectID}) {
		t.Fatalf("Projects = %v, want [%s]", got.Filters.Projects, projectID)
	}
	if got.Filters.APIKeyID == nil || *got.Filters.APIKeyID != apiKeyID {
		t.Fatalf("APIKeyID = %v, want %s", got.Filters.APIKeyID, apiKeyID)
	}
	if got.Filters.ProviderID == nil || *got.Filters.ProviderID != providerID {
		t.Fatalf("ProviderID = %v, want %s", got.Filters.ProviderID, providerID)
	}
	if got.Filters.Route == nil || *got.Filters.Route != "my-route" {
		t.Fatalf("Route = %v, want my-route", got.Filters.Route)
	}
	if got.Filters.State == nil || *got.Filters.State != "running" {
		t.Fatalf("State = %v, want running", got.Filters.State)
	}
	if got.Limit != 25 {
		t.Fatalf("Limit = %d, want 25", got.Limit)
	}
	if got.Cursor == nil || !got.Cursor.At.Equal(cursorTime) || got.Cursor.ID != cursorID {
		t.Fatalf("Cursor = %+v, want at=%s id=%s", got.Cursor, cursorTime, cursorID)
	}

	t.Run("defaults and global principal", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/resources", nil)
		q, err := ParseQuery(req, authz.Principal{AllProjects: true})
		if err != nil {
			t.Fatalf("ParseQuery defaults failed: %v", err)
		}
		if !q.Filters.AllProjects || q.Filters.APIKeyID != nil || q.Filters.ProviderID != nil ||
			q.Filters.Route != nil || q.Filters.State != nil || q.Cursor != nil || q.Limit <= 0 {
			t.Fatalf("unexpected default query: %+v", q)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name       string
			params     url.Values
			wantStatus int
			wantCode   string
			wantField  string
		}{
			{
				name:       "invalid api_key_id",
				params:     url.Values{"api_key_id": {"not-a-uuid"}},
				wantStatus: http.StatusUnprocessableEntity,
				wantCode:   "validation_failed",
				wantField:  "api_key_id",
			},
			{
				name:       "invalid provider_id",
				params:     url.Values{"provider_id": {"bad"}},
				wantStatus: http.StatusUnprocessableEntity,
				wantCode:   "validation_failed",
				wantField:  "provider_id",
			},
			{
				name:       "invalid limit",
				params:     url.Values{"limit": {"0"}},
				wantStatus: http.StatusUnprocessableEntity,
				wantCode:   "validation_failed",
				wantField:  "limit",
			},
			{
				name:       "invalid cursor",
				params:     url.Values{"cursor": {"bad-cursor"}},
				wantStatus: http.StatusBadRequest,
				wantCode:   "invalid_cursor",
			},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/resources?"+tc.params.Encode(), nil)
			_, err := ParseQuery(req, authz.Principal{AllProjects: true})
			prob, ok := errors.AsType[*problem.Problem](err)
			if !ok {
				t.Fatalf("%s: err = %v, want *problem.Problem", tc.name, err)
			}
			if prob.Status != tc.wantStatus || prob.Code != tc.wantCode || prob.Field != tc.wantField {
				t.Errorf("%s: problem = %+v, want status=%d code=%q field=%q", tc.name, prob, tc.wantStatus, tc.wantCode, tc.wantField)
			}
		}
	})
}

func TestAppendClauses(t *testing.T) {
	t.Parallel()
	cols := Columns{
		ProjectID:  "e.project_id",
		APIKeyID:   "e.api_key_id",
		ProviderID: "e.provider_id",
		Route:      "e.route",
		State:      "e.state",
		CreatedAt:  "e.created_at",
		ID:         "e.id",
	}

	t.Run("all filters, extra predicate, and cursor", func(t *testing.T) {
		t.Parallel()
		apiKeyID := uuid.New()
		providerID := uuid.New()
		cursorID := uuid.New()
		cursorAt := time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)
		route := "gpt-batch"
		state := "running"
		projects := []string{uuid.NewString(), uuid.NewString()}

		var b strings.Builder
		b.WriteString("SELECT * FROM entries e WHERE TRUE")
		args := AppendClauses(&b, Query{
			Filters: Filters{
				AllProjects: false,
				Projects:    projects,
				APIKeyID:    &apiKeyID,
				ProviderID:  &providerID,
				Route:       &route,
				State:       &state,
			},
			Cursor: &httpkit.TimeUUIDCursor{At: cursorAt, ID: cursorID},
			Limit:  20,
		}, cols, Predicate{Column: "e.kind", Value: "batch"})

		wantSQL := "SELECT * FROM entries e WHERE TRUE" +
			" AND e.project_id = ANY($1::uuid[])" +
			" AND e.api_key_id = $2" +
			" AND e.provider_id = $3" +
			" AND e.route = $4" +
			" AND e.state = $5" +
			" AND e.kind = $6" +
			" AND (e.created_at, e.id) < ($7, $8)" +
			" ORDER BY e.created_at DESC, e.id DESC LIMIT $9"
		if b.String() != wantSQL {
			t.Fatalf("SQL mismatch:\ngot:  %s\nwant: %s", b.String(), wantSQL)
		}
		wantArgs := []any{projects, apiKeyID, providerID, route, state, "batch", cursorAt, cursorID, 21}
		if !reflect.DeepEqual(args, wantArgs) {
			t.Fatalf("args = %#v, want %#v", args, wantArgs)
		}
	})

	t.Run("all projects omits project filter", func(t *testing.T) {
		t.Parallel()
		var b strings.Builder
		b.WriteString("SELECT * FROM entries e WHERE TRUE")
		args := AppendClauses(&b, Query{
			Filters: Filters{AllProjects: true},
			Limit:   50,
		}, cols)

		wantSQL := "SELECT * FROM entries e WHERE TRUE ORDER BY e.created_at DESC, e.id DESC LIMIT $1"
		if b.String() != wantSQL {
			t.Fatalf("SQL mismatch:\ngot:  %s\nwant: %s", b.String(), wantSQL)
		}
		if !reflect.DeepEqual(args, []any{51}) {
			t.Fatalf("args = %#v, want [51]", args)
		}
	})

	t.Run("scoped principal with empty projects still filters project_id", func(t *testing.T) {
		t.Parallel()
		var b strings.Builder
		b.WriteString("SELECT * FROM entries e WHERE TRUE")
		args := AppendClauses(&b, Query{
			Filters: Filters{AllProjects: false, Projects: []string{}},
			Limit:   10,
		}, Columns{
			ProjectID:  "k.project_id",
			APIKeyID:   "bs.api_key_id",
			ProviderID: "bs.provider_id",
			Route:      "bs.route_slug",
			State:      "COALESCE(r.state, bs.state)",
			CreatedAt:  "bs.created_at",
			ID:         "bs.resource_id",
		})

		wantSQL := "SELECT * FROM entries e WHERE TRUE AND k.project_id = ANY($1::uuid[]) ORDER BY bs.created_at DESC, bs.resource_id DESC LIMIT $2"
		if b.String() != wantSQL {
			t.Fatalf("SQL mismatch:\ngot:  %s\nwant: %s", b.String(), wantSQL)
		}
		if !reflect.DeepEqual(args, []any{[]string{}, 11}) {
			t.Fatalf("args = %#v, want [[]string{}, 11]", args)
		}
	})
}

type testItem struct {
	id        uuid.UUID
	createdAt time.Time
}

type fakeQuerier struct {
	rows pgx.Rows
	err  error
}

func (f fakeQuerier) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

type fakeRows struct {
	pgx.Rows
	items   []testItem
	idx     int
	rowsErr error
	closed  bool
}

func (r *fakeRows) Close()     { r.closed = true }
func (r *fakeRows) Err() error { return r.rowsErr }

func (r *fakeRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeRows) Scan(dest ...any) error {
	item := r.items[r.idx-1]
	*(dest[0].(*uuid.UUID)) = item.id
	*(dest[1].(*time.Time)) = item.createdAt
	return nil
}

func scanTestItem(row pgx.Row) (testItem, error) {
	var item testItem
	err := row.Scan(&item.id, &item.createdAt)
	return item, err
}

func testItemCursor(item testItem) (time.Time, uuid.UUID) {
	return item.createdAt, item.id
}

func TestQueryPage(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	item1 := testItem{id: uuid.MustParse("019605f0-0001-7000-8000-000000000001"), createdAt: baseTime.Add(2 * time.Minute)}
	item2 := testItem{id: uuid.MustParse("019605f0-0002-7000-8000-000000000002"), createdAt: baseTime.Add(1 * time.Minute)}
	item3 := testItem{id: uuid.MustParse("019605f0-0003-7000-8000-000000000003"), createdAt: baseTime}

	t.Run("slices limit+1 and formats next cursor from last returned item", func(t *testing.T) {
		t.Parallel()
		rows := &fakeRows{items: []testItem{item1, item2, item3}}
		got, next, err := QueryPage(context.Background(), fakeQuerier{rows: rows}, "SELECT 1", nil, 2, scanTestItem, testItemCursor)
		if err != nil {
			t.Fatalf("QueryPage unexpected error: %v", err)
		}
		if !rows.closed {
			t.Fatal("expected rows.Close() to be called")
		}
		if !reflect.DeepEqual(got, []testItem{item1, item2}) {
			t.Fatalf("got = %+v, want [%+v, %+v]", got, item1, item2)
		}
		wantCursor := httpkit.FormatTimeUUIDCursor(item2.createdAt, item2.id.String())
		if next == nil || *next != wantCursor {
			t.Fatalf("next = %v, want %q", next, wantCursor)
		}
	})

	t.Run("exact limit returns nil cursor", func(t *testing.T) {
		t.Parallel()
		rows := &fakeRows{items: []testItem{item1, item2}}
		got, next, err := QueryPage(context.Background(), fakeQuerier{rows: rows}, "SELECT 1", nil, 2, scanTestItem, testItemCursor)
		if err != nil {
			t.Fatalf("QueryPage unexpected error: %v", err)
		}
		if len(got) != 2 || next != nil {
			t.Fatalf("got len=%d next=%v, want len=2 next=nil", len(got), next)
		}
	})

	t.Run("empty result returns empty non-nil slice and nil cursor", func(t *testing.T) {
		t.Parallel()
		rows := &fakeRows{}
		got, next, err := QueryPage(context.Background(), fakeQuerier{rows: rows}, "SELECT 1", nil, 5, scanTestItem, testItemCursor)
		if err != nil {
			t.Fatalf("QueryPage unexpected error: %v", err)
		}
		if got == nil || len(got) != 0 || next != nil {
			t.Fatalf("got=%v next=%v, want empty non-nil slice and nil cursor", got, next)
		}
	})

	t.Run("propagates query, scan, and rows errors", func(t *testing.T) {
		t.Parallel()
		queryErr := errors.New("query failed")
		if _, _, err := QueryPage(context.Background(), fakeQuerier{err: queryErr}, "SELECT 1", nil, 5, scanTestItem, testItemCursor); !errors.Is(err, queryErr) {
			t.Fatalf("query error = %v, want %v", err, queryErr)
		}

		scanErr := errors.New("scan failed")
		rows := &fakeRows{items: []testItem{item1}}
		if _, _, err := QueryPage(context.Background(), fakeQuerier{rows: rows}, "SELECT 1", nil, 5, func(pgx.Row) (testItem, error) {
			return testItem{}, scanErr
		}, testItemCursor); !errors.Is(err, scanErr) {
			t.Fatalf("scan error = %v, want %v", err, scanErr)
		}
		if !rows.closed {
			t.Fatal("expected rows.Close() on scan error")
		}

		rowsErr := errors.New("rows iteration failed")
		rowsWithErr := &fakeRows{items: []testItem{item1}, rowsErr: rowsErr}
		if _, _, err := QueryPage(context.Background(), fakeQuerier{rows: rowsWithErr}, "SELECT 1", nil, 5, scanTestItem, testItemCursor); !errors.Is(err, rowsErr) {
			t.Fatalf("rows error = %v, want %v", err, rowsErr)
		}
	})
}
