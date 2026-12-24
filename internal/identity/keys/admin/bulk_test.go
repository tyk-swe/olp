package admin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
)

func TestEscapeLikePattern(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"prod-", "%prod-%"},
		{`100%_test\key`, `%100\%\_test\\key%`},
		{"lk_9f2a", `%lk\_9f2a%`},
	}
	for _, tc := range cases {
		if got := escapeLikePattern(tc.in); got != tc.want {
			t.Errorf("escapeLikePattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseKeyListFilter(t *testing.T) {
	t.Parallel()
	validUUID := uuid.NewString()

	t.Run("valid combined filters", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/api-keys?q=prod_100%25&status=active&project_id="+validUUID+"&created_by="+validUUID, nil)
		filter, err := parseKeyListFilter(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if filter.searchPattern != `%prod\_100\%%` {
			t.Errorf("searchPattern = %v, want %%prod\\_100\\%%%%", filter.searchPattern)
		}
		if filter.status != "active" {
			t.Errorf("status = %q, want active", filter.status)
		}
		if filter.projectFilter != validUUID || filter.installationOnly {
			t.Errorf("projectFilter = %v (installationOnly=%v), want %s", filter.projectFilter, filter.installationOnly, validUUID)
		}
		if filter.createdBy != validUUID {
			t.Errorf("createdBy = %v, want %s", filter.createdBy, validUUID)
		}
	})

	t.Run("installation sentinel", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/api-keys?project_id=installation", nil)
		filter, err := parseKeyListFilter(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !filter.installationOnly || filter.projectFilter != nil {
			t.Fatalf("expected installationOnly=true and nil projectFilter, got %+v", filter)
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		invalidURLs := []string{
			"/api/v1/api-keys?status=unknown",
			"/api/v1/api-keys?project_id=not-a-uuid",
			"/api/v1/api-keys?created_by=not-a-uuid",
			"/api/v1/api-keys?q=" + strings.Repeat("a", maxKeySearchLength+1),
		}
		for _, url := range invalidURLs {
			req := httptest.NewRequest(http.MethodGet, url, nil)
			if _, err := parseKeyListFilter(req); err == nil {
				t.Errorf("expected error for %s", url)
			}
		}
	})
}

func TestDecodeBulkAPIKeysRequest(t *testing.T) {
	t.Parallel()
	id1, etag1 := uuid.NewString(), uuid.NewString()
	id2, etag2 := uuid.NewString(), uuid.NewString()

	makeReq := func(body string, idempotencyKey string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys/bulk", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}
		return req
	}

	t.Run("requires Idempotency-Key", func(t *testing.T) {
		req := makeReq(fmt.Sprintf(`{"action":"pause","items":[{"id":%q,"etag":%q}]}`, id1, etag1), "")
		if _, err := decodeBulkAPIKeysRequest(req); err == nil {
			t.Fatal("expected error when Idempotency-Key is missing")
		}
	})

	t.Run("validates action, item count, duplicates, and UUIDs", func(t *testing.T) {
		overLimit := make([]string, maxBulkAPIKeys+1)
		for i := range overLimit {
			overLimit[i] = fmt.Sprintf(`{"id":%q,"etag":%q}`, uuid.NewString(), uuid.NewString())
		}
		invalidBodies := []string{
			fmt.Sprintf(`{"action":"rotate","items":[{"id":%q,"etag":%q}]}`, id1, etag1),
			`{"action":"pause","items":[]}`,
			`{"action":"pause","items":[` + strings.Join(overLimit, ",") + `]}`,
			fmt.Sprintf(`{"action":"pause","items":[{"id":%q,"etag":%q},{"id":%q,"etag":%q}]}`, id1, etag1, id1, etag2),
			fmt.Sprintf(`{"action":"pause","items":[{"id":"bad","etag":%q}]}`, etag1),
			fmt.Sprintf(`{"action":"pause","items":[{"id":%q,"etag":"bad"}]}`, id1),
		}
		for _, body := range invalidBodies {
			if _, err := decodeBulkAPIKeysRequest(makeReq(body, "idem-1")); err == nil {
				t.Errorf("expected error for body %s", body)
			}
		}
	})

	t.Run("accepts valid request and normalizes UUIDs", func(t *testing.T) {
		body := fmt.Sprintf(`{"action":"revoke","items":[{"id":%q,"etag":%q},{"id":%q,"etag":%q}]}`,
			strings.ToUpper(id1), strings.ToUpper(etag1), id2, etag2)
		got, err := decodeBulkAPIKeysRequest(makeReq(body, "idem-ok"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Action != "revoke" || len(got.Items) != 2 {
			t.Fatalf("unexpected decoded request: %+v", got)
		}
		if got.Items[0].ID != id1 || got.Items[0].ETag != etag1 {
			t.Fatalf("expected lowercase normalized UUIDs, got %+v", got.Items[0])
		}
	})
}

func TestBulkTransitionDecision(t *testing.T) {
	t.Parallel()
	now := time.Now()
	paused, revoked, expired := now, now, now.Add(-time.Minute)

	cases := []struct {
		name    string
		action  string
		key     storedKey
		wantErr bool
	}{
		{"pause active", "pause", storedKey{}, false},
		{"pause already paused", "pause", storedKey{paused: &paused}, true},
		{"pause revoked", "pause", storedKey{revoked: &revoked}, true},
		{"resume paused", "resume", storedKey{paused: &paused}, false},
		{"resume active", "resume", storedKey{}, true},
		{"resume expired", "resume", storedKey{paused: &paused, expires: &expired}, true},
		{"revoke active", "revoke", storedKey{}, false},
		{"revoke paused", "revoke", storedKey{paused: &paused}, false},
		{"revoke already revoked", "revoke", storedKey{revoked: &revoked}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := bulkTransitionDecision(tc.action, tc.key, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("bulkTransitionDecision(%q) error = %v, wantErr %v", tc.action, err, tc.wantErr)
			}
		})
	}
}

func TestBulkAuditAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		action string
		want   string
	}{
		{"pause", pauseKey.event},
		{"resume", resumeKey.event},
		{"revoke", auditActionRevoke},
	}
	for _, tc := range cases {
		if got := bulkAuditAction(tc.action); got != tc.want {
			t.Errorf("bulkAuditAction(%q) = %q, want %q", tc.action, got, tc.want)
		}
	}
}

type bulkFakeRows struct {
	pgx.Rows
	data  [][]any
	index int
}

func (r *bulkFakeRows) Close()                                       {}
func (r *bulkFakeRows) Err() error                                   { return nil }
func (r *bulkFakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *bulkFakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *bulkFakeRows) RawValues() [][]byte                          { return nil }
func (r *bulkFakeRows) Conn() *pgx.Conn                              { return nil }
func (r *bulkFakeRows) Values() ([]any, error)                       { return r.data[r.index-1], nil }
func (r *bulkFakeRows) Next() bool {
	if r.index >= len(r.data) {
		return false
	}
	r.index++
	return true
}
func (r *bulkFakeRows) Scan(dest ...any) error {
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
		case **time.Time:
			if row[i] == nil {
				*target = nil
			} else {
				v := row[i].(time.Time)
				*target = &v
			}
		default:
			return errors.New("unsupported scan target")
		}
	}
	return nil
}

type bulkFakeRow struct {
	values []any
}

func (r bulkFakeRow) Scan(dest ...any) error {
	for i, d := range dest {
		switch target := d.(type) {
		case *string:
			*target = r.values[i].(string)
		case *int64:
			*target = r.values[i].(int64)
		default:
			return errors.New("unsupported scan target")
		}
	}
	return nil
}

type bulkFakeTx struct {
	pgx.Tx
	keys        map[string]storedKey
	now         time.Time
	sqls        []string
	auditInsert int
	auditArgs   []any
}

func (f *bulkFakeTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.sqls = append(f.sqls, sql)
	switch {
	case strings.Contains(sql, "FROM olp.api_keys WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE"):
		ids := args[0].([]string)
		rows := make([][]any, 0, len(ids))
		for _, id := range ids {
			k, ok := f.keys[id]
			if !ok {
				continue
			}
			var rev, paused, exp any
			if k.revoked != nil {
				rev = *k.revoked
			}
			if k.paused != nil {
				paused = *k.paused
			}
			if k.expires != nil {
				exp = *k.expires
			}
			var proj any
			if k.project != nil {
				proj = *k.project
			}
			rows = append(rows, []any{k.id, k.etag, k.name, rev, proj, paused, exp})
		}
		return &bulkFakeRows{data: rows}, nil
	case strings.Contains(sql, "UPDATE olp.api_keys AS k") && strings.Contains(sql, "RETURNING k.id::text,k.paused_at"):
		ids := args[1].([]string)
		rows := make([][]any, len(ids))
		for i, id := range ids {
			rows[i] = []any{id, f.now}
		}
		return &bulkFakeRows{data: rows}, nil
	case strings.Contains(sql, "UPDATE olp.api_keys AS k") && strings.Contains(sql, "RETURNING k.id::text,k.revoked_at"):
		ids := args[0].([]string)
		rows := make([][]any, len(ids))
		for i, id := range ids {
			rows[i] = []any{id, f.now}
		}
		return &bulkFakeRows{data: rows}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (f *bulkFakeTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	f.sqls = append(f.sqls, sql)
	if strings.Contains(sql, "UPDATE olp.runtime_authority") {
		return bulkFakeRow{values: []any{uuid.NewString(), int64(42)}}
	}
	return bulkFakeRow{}
}

func (f *bulkFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.sqls = append(f.sqls, sql)
	if strings.Contains(sql, "INSERT INTO olp.audit") {
		f.auditInsert++
		f.auditArgs = args
	}
	return pgconn.CommandTag{}, nil
}

func TestApplyBulkAPIKeysQueryCountConstant(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	projA := uuid.NewString()
	principal := authz.Principal{
		User:        authz.User{ID: uuid.NewString(), Role: "owner", Active: true},
		Kind:        "user",
		AllProjects: true,
	}

	runBatch := func(t *testing.T, action string, count int) (int, bulkAPIKeysResponse, *bulkFakeTx) {
		t.Helper()
		keys := make(map[string]storedKey, count)
		items := make([]bulkAPIKeyTarget, count)
		for i := range count {
			id := uuid.NewString()
			etag := uuid.NewString()
			var proj *string
			if i%2 == 0 {
				p := projA
				proj = &p
			}
			var paused *time.Time
			if action == "resume" {
				ts := now.Add(-time.Minute)
				paused = &ts
			}
			keys[id] = storedKey{id: id, etag: etag, name: fmt.Sprintf("key-%d", i), project: proj, paused: paused}
			items[i] = bulkAPIKeyTarget{ID: id, ETag: etag}
		}
		req := bulkAPIKeysRequest{Action: action, Items: items}
		sorted := slices.Clone(items)
		slices.SortFunc(sorted, func(a, b bulkAPIKeyTarget) int { return cmp.Compare(a.ID, b.ID) })

		httpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/api-keys/bulk", nil)
		tx := &bulkFakeTx{keys: keys, now: now}
		reply, err := applyBulkAPIKeys(t.Context(), tx, httpReq, principal, req, sorted)
		if err != nil {
			t.Fatalf("applyBulkAPIKeys(%s, %d) error: %v", action, count, err)
		}
		resp := reply.Body.(bulkAPIKeysResponse)
		return len(tx.sqls), resp, tx
	}

	for _, action := range []string{"pause", "resume", "revoke"} {
		t.Run(action, func(t *testing.T) {
			oneCount, oneResp, _ := runBatch(t, action, 1)
			fiftyCount, fiftyResp, fiftyTx := runBatch(t, action, maxBulkAPIKeys)

			if oneCount != fiftyCount {
				t.Fatalf("%s query count grew from %d (1 key) to %d (%d keys)", action, oneCount, fiftyCount, maxBulkAPIKeys)
			}
			if len(oneResp.Succeeded) != 1 || len(fiftyResp.Succeeded) != maxBulkAPIKeys {
				t.Fatalf("unexpected succeeded counts: 1->%d, 50->%d", len(oneResp.Succeeded), len(fiftyResp.Succeeded))
			}
			if fiftyTx.auditInsert != 1 {
				t.Fatalf("expected 1 batched audit insert, got %d", fiftyTx.auditInsert)
			}
			for _, sql := range fiftyTx.sqls {
				if strings.Contains(sql, "CASE $1::text") {
					t.Fatalf("unexpected auditResourceProjectSQL fallback query: %s", sql)
				}
			}
			// Verify installation-scoped (nil project_id) and project-scoped entries are both preserved.
			projectIDs := fiftyTx.auditArgs[9].([]*string)
			if len(projectIDs) != maxBulkAPIKeys {
				t.Fatalf("expected %d audit project IDs, got %d", maxBulkAPIKeys, len(projectIDs))
			}
			hasNil, hasProj := false, false
			for _, p := range projectIDs {
				if p == nil {
					hasNil = true
				} else if *p == projA {
					hasProj = true
				}
			}
			if !hasNil || !hasProj {
				t.Fatalf("expected both nil (installation-scoped) and project-scoped audit project_ids, got hasNil=%t hasProj=%t", hasNil, hasProj)
			}
		})
	}
}
