package sessions

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
)

func TestAccountRecovery(t *testing.T) {
	t.Parallel()

	now := time.Unix(100, 0)
	early, mid, late := now.Add(time.Minute), now.Add(2*time.Minute), now.Add(3*time.Minute)
	chosen := code.Candidate{Position: 2}
	candidates := []codeCandidate{
		{outcome: code.Candidate{Position: 1}, cooldownRetry: &early},
		{outcome: chosen, account: code.Account{Health: "quota_limited", UnavailableUntil: &early}, cooldownRetry: &late},
		{outcome: chosen, account: code.Account{Health: "unavailable", UnavailableUntil: &mid}},
	}
	indefinite := []codeCandidate{{outcome: chosen, account: code.Account{Health: "unavailable"}, cooldownRetry: &early}}
	for _, tc := range []struct {
		pool  []codeCandidate
		busy  int
		retry *time.Time
	}{
		{nil, 0, nil},
		{indefinite, 1, nil},
		{candidates, 1, &mid},
		{candidates[:2], 1, &late},
		{candidates, 2, nil},
	} {
		_, err := unavailableCodeAccount(chosen, tc.pool, []code.Candidate{{Position: tc.busy, Busy: true}}, now)
		var r *code.Refusal
		if !errors.As(err, &r) {
			t.Fatalf("expected refusal, got %v", err)
		}
		if tc.busy == 2 {
			if r.Status != 429 || r.Code != "code_account_busy" || r.RetryAt == nil {
				t.Errorf("busy: %+v", *r)
			}
		} else if r.Status != 503 || r.Code != "code_account_unavailable" || (r.RetryAt == nil) != (tc.retry == nil) ||
			tc.retry != nil && *r.RetryAt != *tc.retry {
			t.Errorf("unavailable: %+v want %v", *r, tc.retry)
		}
	}
}

func TestTreePinsKeepFirstPrincipal(t *testing.T) {
	t.Parallel()

	ids, owners := codeTree(code.Binding{AccountID: "root", Principal: "a"}, []code.Pin{
		{AccountID: "child", Principal: "b"},
		{AccountID: "root", Principal: "c"},
		{AccountID: "child", Principal: "d"},
	})
	if !slices.Equal(ids, []string{"root", "child"}) || !maps.Equal(owners, map[string]string{"root": "a", "child": "b"}) {
		t.Errorf("%v %v", ids, owners)
	}
}

func TestCodeAdmission(t *testing.T) {
	t.Parallel()

	op := code.Operation{Name: "generate", Model: "model", Identity: code.Identity{Conversation: "thread"}}
	if err := validateCodeAdmission(Admission{Operation: op, EndUserDigest: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	for want, in := range map[string]Admission{
		"code_invalid_attribution": {Operation: op, Attribution: map[string]string{"bad key": "a"}},
		"code_end_user_invalid":    {Operation: op, EndUserDigest: "abc"},
		"code_identity_invalid": {Operation: code.Operation{
			Name:     op.Name,
			Model:    op.Model,
			Identity: code.Identity{Conversation: "a", Parent: "a"},
		}},
		"code_operation_invalid": {Operation: code.Operation{Identity: op.Identity, Model: op.Model}},
		"code_model_invalid":     {Operation: code.Operation{Identity: op.Identity, Name: op.Name, Model: strings.Repeat("a", 201)}},
	} {
		var r *code.Refusal
		if err := validateCodeAdmission(in); !errors.As(err, &r) || r.Status != 400 || r.Code != want {
			t.Errorf("want %s got %v", want, err)
		}
	}
}

func TestPaidCodeBudgetOwners(t *testing.T) {
	t.Parallel()

	a := authority.Authority{ID: "key"}
	var in PaidAdmission
	in.Route.ID, in.Route.Slug, in.Route.ProjectID = "route", "primary", "project"
	in.Provider.ID, in.Slot.ID = "provider", "slot"
	base := []string{
		"key",
		"route",
		"provider",
		"slot",
		limits.KeyRouteBudgetID("key", "primary"),
		limits.AggregateBudgetID("project", "project"),
	}
	check := func(want []string) {
		t.Helper()
		got := paidCodeOwners(a, in)
		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("owners %v want %v", got, want)
		}
	}
	check(base)
	a.InstallationID, a.OrganizationID, a.BudgetGroup.ID = "installation", new("org"), new("group")
	in.EndUserDigest = strings.Repeat("a", 64)
	in.Attribution = map[string]string{"team": "blue"}
	check(append(base, "group", limits.AggregateBudgetID("installation", "installation"), limits.AggregateBudgetID("organization", "org"), limits.AttributionBudgetID("project", "team", "blue"), limits.EndUserKeyID("key", in.EndUserDigest), limits.EndUserProjectID("project", in.EndUserDigest)))
}

func TestCodexAccountSelectionMetrics(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Minute)
	allowance := func(rem float64, reset *time.Time, obs time.Time) *code.Allowance {
		return &code.Allowance{
			ObservedAt: obs,
			Windows: []code.AllowanceWindow{{
				LimitID: "codex", Window: "primary", Unit: code.AllowanceUnitPercent,
				Evidence: code.AllowanceEvidencePassive, UsedPercent: 100 - rem, RemainingPercent: rem,
				ResetsAt: reset, ObservedAt: obs,
			}},
		}
	}

	healthyW, healthyTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(80, &future, now)}, 1, 0, 0, false, now)
	lowW, lowTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(5, &future, now)}, 1, 0, 0, false, now)
	unknownW, unknownTier := codexAccountSelectionMetrics(code.Account{}, 1, 0, 0, false, now)
	expiredW, expiredTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(0, &past, now.Add(-2*time.Hour))}, 1, 0, 0, false, now)
	busyW, busyTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(80, &future, now)}, 1, 2, 0, false, now)
	burstW, burstTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(80, &future, now)}, 1, 0, 10, false, now)
	coolW, coolTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(80, &future, now)}, 1, 0, 0, true, now)

	if healthyTier != 0 || lowTier != 2 || unknownTier != 0 || expiredTier != 0 || busyTier != 1 || burstTier != 0 || coolTier != 0 {
		t.Fatalf("tiers healthy=%d low=%d unknown=%d expired=%d busy=%d burst=%d cool=%d", healthyTier, lowTier, unknownTier, expiredTier, busyTier, burstTier, coolTier)
	}
	if !(healthyW > unknownW && unknownW > lowW) {
		t.Fatalf("headroom weights healthy=%d unknown=%d low=%d", healthyW, unknownW, lowW)
	}
	if expiredW != unknownW {
		t.Fatalf("expired reset window should be treated as unknown: expired=%d unknown=%d", expiredW, unknownW)
	}
	if !(busyW < healthyW && burstW < healthyW && coolW < healthyW) {
		t.Fatalf("damping weights healthy=%d busy=%d burst=%d cool=%d", healthyW, busyW, burstW, coolW)
	}

	proW, proTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(80, &future, now)}, 3, 3, 6, false, now)
	plusW, plusTier := codexAccountSelectionMetrics(code.Account{Allowance: allowance(80, &future, now)}, 1, 1, 2, false, now)
	if proTier != 0 || plusTier != 0 || proW < plusW*3-2 || proW > plusW*3+2 {
		t.Fatalf("weight-normalized damping ratio mismatch: pro=(%d,%d) plus=(%d,%d)", proW, proTier, plusW, plusTier)
	}
}
