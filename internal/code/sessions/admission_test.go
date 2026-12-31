package sessions

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

func TestCodeAuthorityOperationLoadsEndUsers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		op   codeAuthorityOperation
		want bool
	}{
		{codeInference, true},
		{codePaidInference, true},
		{codeResearch, true},
		{codeModels, false},
		{codeThreadStatus, false},
	} {
		if got := tc.op.loadsEndUsers(); got != tc.want {
			t.Errorf("op %d loadsEndUsers() = %v, want %v", tc.op, got, tc.want)
		}
	}
}

type fakeEndUserRow struct {
	active    bool
	found     bool
	template  *string
	rawLimits []byte
	blocked   bool
	err       error
}

func (r fakeEndUserRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*bool) = r.active
	*dest[1].(*bool) = r.found
	*dest[2].(**string) = r.template
	*dest[3].(*[]byte) = r.rawLimits
	*dest[4].(*bool) = r.blocked
	return nil
}

type fakeEndUserQueryer struct {
	t            *testing.T
	row          fakeEndUserRow
	queryRowSQL  string
	queryRowArgs []any
	queryCalls   int
}

func (q *fakeEndUserQueryer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	q.t.Fatal("unexpected Exec call")
	return pgconn.CommandTag{}, nil
}

func (q *fakeEndUserQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	q.queryCalls++
	q.t.Fatal("regression: full-table Query called on olp.project_end_users instead of single-row QueryRow")
	return nil, nil
}

func (q *fakeEndUserQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.queryRowSQL = sql
	q.queryRowArgs = args
	return q.row
}

func TestLoadCodeProjectEndUserPointLookupAndRegression(t *testing.T) {
	t.Parallel()

	projectID := "11111111-2222-3333-4444-555555555555"
	digest := strings.Repeat("a", 64)
	templates := authority.LimitTemplates{
		"pro": {RequestsPerMinute: new(int64(120)), MonthlyCostLimit: new("250.00")},
	}
	proTier := "pro"

	t.Run("inactive project returns nil", func(t *testing.T) {
		q := &fakeEndUserQueryer{t: t, row: fakeEndUserRow{active: false, found: false}}
		got, err := loadCodeProjectEndUser(t.Context(), q, projectID, digest, templates)
		if err != nil {
			t.Fatal(err)
		}
		if got != nil {
			t.Fatalf("got %+v, want nil", got)
		}
		if !strings.Contains(q.queryRowSQL, "EXISTS(SELECT 1 FROM olp.project_end_users WHERE project_id=$1)") || !strings.Contains(q.queryRowSQL, "u.end_user_digest=$2") {
			t.Fatalf("unexpected query SQL: %s", q.queryRowSQL)
		}
		if len(q.queryRowArgs) != 2 || q.queryRowArgs[0] != projectID || q.queryRowArgs[1] != digest {
			t.Fatalf("unexpected args: %v", q.queryRowArgs)
		}
	})

	t.Run("active project with empty or unregistered digest preserves Active", func(t *testing.T) {
		q := &fakeEndUserQueryer{t: t, row: fakeEndUserRow{active: true, found: false}}
		got, err := loadCodeProjectEndUser(t.Context(), q, projectID, "", templates)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || !got.Active() || got.Len() != 0 {
			t.Fatalf("got %+v, want active empty registry", got)
		}
	})

	t.Run("matching row compiles tier and custom limits and blocked flag", func(t *testing.T) {
		q := &fakeEndUserQueryer{
			t: t,
			row: fakeEndUserRow{
				active:    true,
				found:     true,
				template:  &proTier,
				rawLimits: []byte(`{"requests_per_minute":60}`),
				blocked:   true,
			},
		}
		got, err := loadCodeProjectEndUser(t.Context(), q, projectID, digest, templates)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || !got.Active() || got.Len() != 1 || !got.Blocks(digest) {
			t.Fatalf("got %+v, want active blocked 1-entry registry", got)
		}
		resolved, ok := got.Lookup(digest)
		if !ok || resolved.RequestsPerMinute == nil || *resolved.RequestsPerMinute != 60 || resolved.MonthlyCostLimit == nil || *resolved.MonthlyCostLimit != "250.00" {
			t.Fatalf("lookup = (%+v, %v), want rpm=60 monthly=250.00", resolved, ok)
		}
	})
}

func TestAuthorizeResearchValidatesEndUserDigest(t *testing.T) {
	t.Parallel()

	store := &Store{}
	route := code.Route{Tools: &code.ResearchTools{Services: []string{"search"}}}
	_, _, err := store.AuthorizeResearch(t.Context(), route, "key-1", "search", "not-a-digest")
	var refusal *code.Refusal
	if !errors.As(err, &refusal) || refusal.Status != 400 || refusal.Code != "code_end_user_invalid" {
		t.Fatalf("got %v, want 400 code_end_user_invalid", err)
	}
}
