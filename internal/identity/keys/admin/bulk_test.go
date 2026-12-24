package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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
