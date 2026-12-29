package projects

import (
	"encoding/json"
	"fmt"
	"net/http"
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

	// Reject total_cost_limit and budget_duration consistent with normalizedShared.
	_, err = normalizeEndUserUpsert(digest, nil, &authority.AdmissionLimits{
		TotalCostLimit: new("100.00"),
	}, false)
	if err == nil {
		t.Fatal("expected error for total_cost_limit")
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
