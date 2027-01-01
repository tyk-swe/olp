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
	deactivated := code.ThreadAccountEvidence{Eligible: true, Health: "deactivated", HealthObservedAt: &healthyAt}
	if got := code.AssessThreadStatus(threadStatusTime(10, 2), false, []code.ThreadAccountEvidence{deactivated}); got.Status != code.ThreadUnavailable || got.RetryAt != nil {
		t.Fatalf("deactivated status = %+v, want unavailable without a retry time", got)
	}
}
