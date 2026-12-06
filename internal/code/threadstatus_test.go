package code_test

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
)

func threadStatusTime(hour, minute int) time.Time {
	return time.Date(2026, 11, 5, hour, minute, 0, 0, time.UTC)
}

func coolingThreadEvidence() code.ThreadAccountEvidence {
	observed := threadStatusTime(10, 0)
	retry := threadStatusTime(10, 5)
	return code.ThreadAccountEvidence{
		Eligible:           true,
		Health:             "unavailable",
		HealthObservedAt:   &observed,
		UnavailableUntil:   &retry,
		CooldownRetryAt:    &retry,
		CooldownObservedAt: &observed,
	}
}

func TestThreadStatusCooldownShowsRetryThenUnknown(t *testing.T) {
	observed := threadStatusTime(10, 0)
	retry := threadStatusTime(10, 5)
	before := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{coolingThreadEvidence()})
	if before.Status != code.ThreadUnavailable || before.RetryAt == nil || !before.RetryAt.Equal(retry) ||
		before.LastObservedAt == nil || !before.LastObservedAt.Equal(observed) || !before.CheckedAt.Equal(threadStatusTime(10, 2)) {
		t.Fatalf("status at 10:02 = %+v, want unavailable with retry at 10:05 and last observed 10:00", before)
	}
	after := code.AssessThreadStatus(threadStatusTime(10, 6), false, []code.ThreadAccountEvidence{coolingThreadEvidence()})
	if after.Status != code.ThreadUnknown || after.RetryAt != nil ||
		after.LastObservedAt == nil || !after.LastObservedAt.Equal(observed) || !after.CheckedAt.Equal(threadStatusTime(10, 6)) {
		t.Fatalf("status at 10:06 = %+v, want unknown with no retry time and last observed 10:00", after)
	}
}

func TestThreadStatusNeedsPositiveEvidenceForAvailable(t *testing.T) {
	healthyAt := threadStatusTime(10, 7)
	recovered := code.ThreadAccountEvidence{Eligible: true, Health: "healthy", HealthObservedAt: &healthyAt, CooldownRetryAt: coolingThreadEvidence().CooldownRetryAt, CooldownObservedAt: coolingThreadEvidence().CooldownObservedAt}
	if got := code.AssessThreadStatus(threadStatusTime(10, 8), false, []code.ThreadAccountEvidence{recovered}); got.Status != code.ThreadAvailable || got.RetryAt != nil {
		t.Fatalf("recovered status = %+v, want available", got)
	}
	earlyHealthy := threadStatusTime(10, 3)
	otherModel := code.ThreadAccountEvidence{Eligible: true, Health: "healthy", HealthObservedAt: &earlyHealthy, CooldownRetryAt: coolingThreadEvidence().CooldownRetryAt, CooldownObservedAt: coolingThreadEvidence().CooldownObservedAt}
	if got := code.AssessThreadStatus(threadStatusTime(10, 6), false, []code.ThreadAccountEvidence{otherModel}); got.Status != code.ThreadUnknown || got.RetryAt != nil {
		t.Fatalf("status with health observed before the deadline passed = %+v, want unknown", got)
	}
	neverObserved := code.ThreadAccountEvidence{Eligible: true, Health: "unknown"}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{neverObserved}); got.Status != code.ThreadUnknown || got.LastObservedAt != nil || got.RetryAt != nil {
		t.Fatalf("unobserved status = %+v, want unknown without observation or retry times", got)
	}
	steadyAt := threadStatusTime(9, 30)
	steady := code.ThreadAccountEvidence{Eligible: true, Health: "healthy", HealthObservedAt: &steadyAt}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{steady}); got.Status != code.ThreadAvailable {
		t.Fatalf("steady status = %+v, want available", got)
	}
}

func TestThreadStatusBlockersWithoutKnownDeadlineHaveNoRetry(t *testing.T) {
	observed := threadStatusTime(10, 0)
	noDeadline := code.ThreadAccountEvidence{Eligible: true, Health: "quota_limited", HealthObservedAt: &observed}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{noDeadline}); got.Status != code.ThreadUnavailable || got.RetryAt != nil {
		t.Fatalf("quota status = %+v, want unavailable without a retry time", got)
	}
	exhausted := code.ThreadAccountEvidence{Eligible: true, Health: "healthy", HealthObservedAt: &observed, Allowance: &code.Allowance{
		Windows:    []code.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: code.AllowanceUnitPercent, Evidence: code.AllowanceEvidencePassive, UsedPercent: 100, RemainingPercent: 0, ObservedAt: observed}},
		ObservedAt: observed,
	}}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{exhausted}); got.Status != code.ThreadUnavailable || got.RetryAt != nil {
		t.Fatalf("exhausted status = %+v, want unavailable without a retry time", got)
	}
	reset := threadStatusTime(10, 5)
	exhausted.Allowance.Windows[0].ResetsAt = &reset
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{exhausted}); got.Status != code.ThreadUnavailable || got.RetryAt == nil || !got.RetryAt.Equal(reset) {
		t.Fatalf("exhausted status with reset = %+v, want unavailable with retry at the reset", got)
	}
	if got := code.AssessThreadStatus(threadStatusTime(10, 6), false, []code.ThreadAccountEvidence{exhausted}); got.Status != code.ThreadUnknown || got.RetryAt != nil {
		t.Fatalf("exhausted status after reset = %+v, want unknown without a retry time", got)
	}
}

func TestThreadStatusAggregatesTreeAccounts(t *testing.T) {
	healthyAt := threadStatusTime(9, 30)
	healthy := code.ThreadAccountEvidence{Eligible: true, Health: "healthy", HealthObservedAt: &healthyAt}
	retry := threadStatusTime(10, 5)
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{healthy, coolingThreadEvidence()}); got.Status != code.ThreadUnavailable || got.RetryAt == nil || !got.RetryAt.Equal(retry) {
		t.Fatalf("mixed tree status = %+v, want unavailable until the blocked account clears", got)
	}
	unobserved := code.ThreadAccountEvidence{Eligible: true, Health: "unknown"}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{healthy, unobserved}); got.Status != code.ThreadUnknown {
		t.Fatalf("tree with unobserved account = %+v, want unknown", got)
	}
	ineligible := code.ThreadAccountEvidence{Eligible: false, Health: "healthy", HealthObservedAt: &healthyAt}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{ineligible}); got.Status != code.ThreadUnavailable || got.RetryAt != nil {
		t.Fatalf("ineligible status = %+v, want unavailable without a retry time", got)
	}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), true, []code.ThreadAccountEvidence{healthy}); got.Status != code.ThreadUnavailable || got.RetryAt != nil {
		t.Fatalf("retired status = %+v, want unavailable without a retry time", got)
	}
}
