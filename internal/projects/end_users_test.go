package projects

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func TestResolveEndUserDigest(t *testing.T) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	digestFn := func(projectID *string, identifier string) string {
		return secrets.DigestEndUser(authKey, projectID, identifier)
	}
	projectID := "11111111-2222-3333-4444-555555555555"

	t.Run("raw end_user_id resolves to server HMAC digest", func(t *testing.T) {
		raw := "cust_acme_42"
		got, err := resolveEndUserDigest(digestFn, projectID, &raw, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := secrets.DigestEndUser(authKey, &projectID, raw)
		if got != want {
			t.Fatalf("digest = %q, want %q", got, want)
		}
	})

	t.Run("valid 64-char hex digest accepted directly", func(t *testing.T) {
		hexDigest := strings.Repeat("a", 64)
		got, err := resolveEndUserDigest(digestFn, projectID, nil, &hexDigest)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != hexDigest {
			t.Fatalf("digest = %q, want %q", got, hexDigest)
		}
	})

	t.Run("invalid raw end_user_id rejected without echoing raw value", func(t *testing.T) {
		secretRaw := "bad customer with spaces!"
		_, err := resolveEndUserDigest(digestFn, projectID, &secretRaw, nil)
		assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "end_user_id", "Provide a valid end-user identifier.")
		if strings.Contains(err.Error(), secretRaw) {
			t.Fatalf("error echoed raw end_user_id: %v", err)
		}
	})

	t.Run("both raw ID and digest rejected", func(t *testing.T) {
		raw := "cust_1"
		hexDigest := strings.Repeat("b", 64)
		_, err := resolveEndUserDigest(digestFn, projectID, &raw, &hexDigest)
		assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "end_user_id", "Provide either end_user_id or end_user_digest, not both.")
	})

	t.Run("neither raw ID nor digest rejected", func(t *testing.T) {
		_, err := resolveEndUserDigest(digestFn, projectID, nil, nil)
		assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "end_user_id", "Provide either end_user_id or end_user_digest.")
	})
}

func TestNormalizeEndUserUpsertAndDigestOnlyInvariant(t *testing.T) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"
	rawID := "customer-secret-id-99"
	digest := secrets.DigestEndUser(authKey, &projectID, rawID)

	tier := "pro"
	canonical, err := normalizeEndUserUpsert(digest, &tier, &authority.AdmissionLimits{
		MonthlyCostLimit: new("150.00"),
	}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	serialized, err := json.Marshal(canonical)
	if err != nil {
		t.Fatalf("marshal canonical: %v", err)
	}
	if strings.Contains(string(serialized), rawID) {
		t.Fatalf("canonical audit/replay payload contains raw end_user_id: %s", serialized)
	}
	if canonical.EndUserDigest != digest || canonical.LimitTemplate == nil || *canonical.LimitTemplate != "pro" || !canonical.Blocked {
		t.Fatalf("unexpected canonical payload: %+v", canonical)
	}

	// A duration always needs a total cap.
	_, err = normalizeEndUserUpsert(digest, nil, &authority.AdmissionLimits{
		BudgetDuration: new("1h"),
	}, false)
	if err == nil {
		t.Fatal("expected error for duration without a total limit")
	}
}

func TestNormalizeBulkProjectEndUsersBeyond256(t *testing.T) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	digestFn := func(projectID *string, identifier string) string {
		return secrets.DigestEndUser(authKey, projectID, identifier)
	}
	projectID := "11111111-2222-3333-4444-555555555555"

	items := make([]projectEndUserUpsertInput, 300)
	tier := "pro"
	for i := range items {
		raw := fmt.Sprintf("bulk_user_%04d", i)
		items[i] = projectEndUserUpsertInput{
			EndUserID:     &raw,
			LimitTemplate: &tier,
			Blocked:       i%10 == 0,
		}
	}
	canonical, err := normalizeBulkProjectEndUsers(digestFn, projectID, items)
	if err != nil {
		t.Fatalf("bulk normalize 300 items failed: %v", err)
	}
	if len(canonical) != 300 {
		t.Fatalf("len = %d, want 300", len(canonical))
	}

	// Duplicate detection across raw ID and its equivalent SHA-256 digest.
	raw := "dup_user"
	dupDigest := secrets.DigestEndUser(authKey, &projectID, raw)
	_, err = normalizeBulkProjectEndUsers(digestFn, projectID, []projectEndUserUpsertInput{
		{EndUserID: &raw},
		{EndUserDigest: &dupDigest},
	})
	assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "items", "Each end user may appear only once per bulk request.")
}

func TestProjectEndUserParams(t *testing.T) {
	const validProjectID = "11111111-2222-3333-4444-555555555555"
	validDigest := strings.Repeat("a", 64)

	newReq := func(projectID, digest string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+projectID+"/end-users/"+digest, nil)
		req.SetPathValue("project_id", projectID)
		req.SetPathValue("end_user_digest", digest)
		return req
	}

	t.Run("valid project_id and end_user_digest", func(t *testing.T) {
		gotProjectID, gotDigest, err := projectEndUserParams(newReq(validProjectID, validDigest))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotProjectID != validProjectID {
			t.Errorf("projectID = %q, want %q", gotProjectID, validProjectID)
		}
		if gotDigest != validDigest {
			t.Errorf("digest = %q, want %q", gotDigest, validDigest)
		}
	})

	t.Run("invalid project_id validated before invalid end_user_digest", func(t *testing.T) {
		gotProjectID, gotDigest, err := projectEndUserParams(newReq("not-a-uuid", "not-a-digest"))
		if gotProjectID != "" || gotDigest != "" {
			t.Errorf("got (%q, %q), want empty strings", gotProjectID, gotDigest)
		}
		assertProblem(t, err, http.StatusBadRequest, "invalid_identifier", "", "Use a valid UUID.")
	})

	t.Run("invalid end_user_digest rejected when project_id is valid", func(t *testing.T) {
		gotProjectID, gotDigest, err := projectEndUserParams(newReq(validProjectID, "NOT-A-VALID-DIGEST"))
		if gotProjectID != "" || gotDigest != "" {
			t.Errorf("got (%q, %q), want empty strings", gotProjectID, gotDigest)
		}
		assertProblem(t, err, http.StatusBadRequest, "invalid_identifier", "", "Use a 64-character lowercase SHA-256 hex digest.")
	})
}

func TestProjectEndUserRecordUnmarshalLimits(t *testing.T) {
	t.Run("empty rawLimits is a no-op", func(t *testing.T) {
		rec := projectEndUserRecord{
			Limits: authority.AdmissionLimits{
				MonthlyCostLimit: new("25.00"),
			},
		}
		if err := rec.unmarshalLimits(nil); err != nil {
			t.Fatalf("unexpected error for nil rawLimits: %v", err)
		}
		if err := rec.unmarshalLimits([]byte{}); err != nil {
			t.Fatalf("unexpected error for empty rawLimits: %v", err)
		}
		if rec.Limits.MonthlyCostLimit == nil || *rec.Limits.MonthlyCostLimit != "25.00" {
			t.Fatalf("existing limits modified on empty rawLimits: %+v", rec.Limits)
		}
	})

	t.Run("valid JSON unmarshals into Limits", func(t *testing.T) {
		var rec projectEndUserRecord
		err := rec.unmarshalLimits([]byte(`{"monthly_cost_limit":"150.00","requests_per_minute":60}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Limits.MonthlyCostLimit == nil || *rec.Limits.MonthlyCostLimit != "150.00" {
			t.Errorf("MonthlyCostLimit = %v, want 150.00", rec.Limits.MonthlyCostLimit)
		}
		if rec.Limits.RequestsPerMinute == nil || *rec.Limits.RequestsPerMinute != 60 {
			t.Errorf("RequestsPerMinute = %v, want 60", rec.Limits.RequestsPerMinute)
		}
	})

	t.Run("invalid JSON returns error", func(t *testing.T) {
		var rec projectEndUserRecord
		if err := rec.unmarshalLimits([]byte(`{bad json`)); err == nil {
			t.Fatal("expected error for malformed JSON, got nil")
		}
	})
}

func TestProjectEndUserRecordHydrateLimits(t *testing.T) {
	templates := authority.LimitTemplates{
		"pro": {
			MonthlyCostLimit:  new("100.00"),
			RequestsPerMinute: new(int64(30)),
		},
	}

	t.Run("unmarshals custom limits and compiles effective limits with template", func(t *testing.T) {
		rec := projectEndUserRecord{
			LimitTemplate: new("pro"),
		}
		err := rec.hydrateLimits([]byte(`{"monthly_cost_limit":"50.00"}`), templates)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.Limits.MonthlyCostLimit == nil || *rec.Limits.MonthlyCostLimit != "50.00" {
			t.Errorf("Limits.MonthlyCostLimit = %v, want 50.00", rec.Limits.MonthlyCostLimit)
		}
		if rec.EffectiveLimits.MonthlyCostLimit == nil || *rec.EffectiveLimits.MonthlyCostLimit != "50.00" {
			t.Errorf("EffectiveLimits.MonthlyCostLimit = %v, want 50.00", rec.EffectiveLimits.MonthlyCostLimit)
		}
		if rec.EffectiveLimits.RequestsPerMinute == nil || *rec.EffectiveLimits.RequestsPerMinute != 30 {
			t.Errorf("EffectiveLimits.RequestsPerMinute = %v, want 30", rec.EffectiveLimits.RequestsPerMinute)
		}
	})

	t.Run("empty rawLimits still compiles template effective limits", func(t *testing.T) {
		rec := projectEndUserRecord{
			LimitTemplate: new("pro"),
		}
		if err := rec.hydrateLimits(nil, templates); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rec.EffectiveLimits.MonthlyCostLimit == nil || *rec.EffectiveLimits.MonthlyCostLimit != "100.00" {
			t.Errorf("EffectiveLimits.MonthlyCostLimit = %v, want 100.00", rec.EffectiveLimits.MonthlyCostLimit)
		}
		if rec.EffectiveLimits.RequestsPerMinute == nil || *rec.EffectiveLimits.RequestsPerMinute != 30 {
			t.Errorf("EffectiveLimits.RequestsPerMinute = %v, want 30", rec.EffectiveLimits.RequestsPerMinute)
		}
	})

	t.Run("invalid JSON returns error without populating effective limits", func(t *testing.T) {
		rec := projectEndUserRecord{
			LimitTemplate: new("pro"),
		}
		if err := rec.hydrateLimits([]byte(`{bad json`), templates); err == nil {
			t.Fatal("expected error for malformed JSON, got nil")
		}
		if rec.EffectiveLimits.MonthlyCostLimit != nil || rec.EffectiveLimits.RequestsPerMinute != nil {
			t.Errorf("EffectiveLimits populated on error: %+v", rec.EffectiveLimits)
		}
	})
}

func TestProjectEndUserRecordCanonical(t *testing.T) {
	tier := "pro"
	rec := projectEndUserRecord{
		EndUserDigest: strings.Repeat("c", 64),
		LimitTemplate: &tier,
		Limits: authority.AdmissionLimits{
			MonthlyCostLimit: new("50.00"),
		},
		EffectiveLimits: authority.AdmissionLimits{
			MonthlyCostLimit: new("100.00"),
		},
		Blocked:   true,
		ETag:      "etag-123",
		CreatedAt: "2026-01-01T00:00:00Z",
		UpdatedAt: "2026-01-02T00:00:00Z",
	}

	got := rec.canonical()
	if got.EndUserDigest != rec.EndUserDigest {
		t.Errorf("EndUserDigest = %q, want %q", got.EndUserDigest, rec.EndUserDigest)
	}
	if got.LimitTemplate != rec.LimitTemplate || *got.LimitTemplate != "pro" {
		t.Errorf("LimitTemplate = %v, want %v", got.LimitTemplate, rec.LimitTemplate)
	}
	if got.Limits.MonthlyCostLimit == nil || *got.Limits.MonthlyCostLimit != "50.00" {
		t.Errorf("Limits = %+v, want MonthlyCostLimit=50.00", got.Limits)
	}
	if !got.Blocked {
		t.Errorf("Blocked = false, want true")
	}
}
