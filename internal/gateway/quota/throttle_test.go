package quota

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

type throttleTestStore struct {
	costDenied      bool
	costDimension   limits.Dimension
	rateDenied      bool
	rateDenyAfter   int
	rateCalls       int
	lastRateRPM     int64
	lastRateTPM     int64
	lastRateKey     string
	recordedRateRPM []int64
	recordedRateTPM []int64
}

func (s *throttleTestStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		reply, err := s.Do(ctx, cmd...)
		if err != nil {
			return nil, err
		}
		replies[i] = reply
	}
	return replies, nil
}

func (s *throttleTestStore) Do(_ context.Context, a ...string) (any, error) {
	key := a[3]
	if !strings.HasSuffix(key, ":rate") {
		if s.costDenied {
			dim := s.costDimension
			if dim == "" {
				dim = limits.DimensionDailyCost
			}
			return []any{int64(1), int64(0), string(dim), int64(2000), int64(1), int64(1)}, nil
		}
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(1)}, nil
	}
	// Refund command has 6 args after key+numkeys.
	if len(a[5:]) == 6 {
		return int64(1), nil
	}
	// Reserve rate command: a[3]=rateKey, a[4]=concKey, a[5]=rpm, a[6]=tpm, a[7]=tokens...
	s.rateCalls++
	s.lastRateKey = key
	if rpm, err := strconv.ParseInt(a[5], 10, 64); err == nil {
		s.lastRateRPM = rpm
		s.recordedRateRPM = append(s.recordedRateRPM, rpm)
	}
	if tpm, err := strconv.ParseInt(a[6], 10, 64); err == nil {
		s.lastRateTPM = tpm
		s.recordedRateTPM = append(s.recordedRateTPM, tpm)
	}
	if s.rateDenied || (s.rateDenyAfter > 0 && s.rateCalls > s.rateDenyAfter) {
		return []any{int64(2), int64(0), "rpm", int64(1500), int64(1), int64(0)}, nil
	}
	return []any{int64(2), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
}

func newThrottleTestAdmission(t *testing.T, store *throttleTestStore, logger *slog.Logger) *Admission {
	t.Helper()
	runner, err := scripts.NewRunner(store, "quota")
	if err != nil {
		t.Fatal(err)
	}
	if logger == nil {
		logger = discard
	}
	return NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailOpen }, logger)
}

func TestScaleRateLimitFloorAtOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		limit int64
		pct   int
		want  int64
	}{
		{100, 25, 25},
		{10, 25, 2},
		{1, 10, 1},
		{3, 10, 1},
		{50, 1, 1},
		{1000, 99, 990},
	}
	for _, tc := range cases {
		if got := scaleRateLimit(tc.limit, tc.pct); got == nil || *got != tc.want {
			t.Errorf("scaleRateLimit(%d, %d) = %v, want %d", tc.limit, tc.pct, got, tc.want)
		}
	}
}

func TestEnforcementModesHardSoftThrottle(t *testing.T) {
	t.Parallel()

	t.Run("hard mode rejects exhausted cost with 429 budget_exhausted", func(t *testing.T) {
		t.Parallel()
		store := &throttleTestStore{costDenied: true, costDimension: limits.DimensionDailyCost}
		adm := newThrottleTestAdmission(t, store, nil)
		caller := authority.Authority{
			ID:       uuid.NewString(),
			LookupID: "hard_key",
			Policy: authority.KeyPolicy{
				RequestsPerMinute: new(int64(100)),
				DailyCostLimit:    new("10"),
				EnforcementMode:   "hard",
			},
		}
		lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), KeyRequest{
			TTL:  time.Minute,
			Cost: CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"},
		})
		if lease != nil || failure == nil || failure.Status != 429 || failure.Code != "budget_exhausted" {
			t.Fatalf("expected 429 budget_exhausted, got lease=%v failure=%+v", lease, failure)
		}
		dailyRej := adm.BudgetRejections(limits.DimensionDailyCost)
		dailyThr := adm.BudgetThrottles(limits.DimensionDailyCost)
		if dailyRej != 1 || dailyThr != 0 {
			t.Fatalf("counters mismatch: rejections=%d throttles=%d", dailyRej, dailyThr)
		}
	})

	t.Run("soft mode admits exhausted cost and increments budget rejections not throttles", func(t *testing.T) {
		t.Parallel()
		store := &throttleTestStore{costDenied: true, costDimension: limits.DimensionWeeklyCost}
		adm := newThrottleTestAdmission(t, store, nil)
		caller := authority.Authority{
			ID:       uuid.NewString(),
			LookupID: "soft_key",
			Policy: authority.KeyPolicy{
				RequestsPerMinute: new(int64(100)),
				WeeklyCostLimit:   new("10"),
				EnforcementMode:   "soft",
			},
		}
		lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), KeyRequest{
			TTL:  time.Minute,
			Cost: CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"},
		})
		if failure != nil || lease == nil {
			t.Fatalf("expected soft admission, got lease=%v failure=%+v", lease, failure)
		}
		weeklyRej := adm.BudgetRejections(limits.DimensionWeeklyCost)
		weeklyThr := adm.BudgetThrottles(limits.DimensionWeeklyCost)
		if weeklyRej != 1 || weeklyThr != 0 {
			t.Fatalf("counters mismatch: weeklyRej=%d weeklyThr=%d", weeklyRej, weeklyThr)
		}
	})

	t.Run("throttle mode scales RPM/TPM, emits counter and warning log, and returns 429 rate_limit_exceeded when throttled capacity fills", func(t *testing.T) {
		t.Parallel()
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		store := &throttleTestStore{costDenied: true, costDimension: limits.DimensionDailyCost}
		adm := newThrottleTestAdmission(t, store, logger)
		caller := authority.Authority{
			ID:       uuid.NewString(),
			LookupID: "throttle_key",
			Policy: authority.KeyPolicy{
				RequestsPerMinute: new(int64(10)),
				TokensPerMinute:   new(int64(50)),
				DailyCostLimit:    new("5"),
				EnforcementMode:   "throttle",
				ThrottlePercent:   new(25), // RPM -> 2, TPM -> 12
			},
		}
		req := KeyRequest{
			Tokens: 5,
			TTL:    time.Minute,
			Cost:   CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"},
		}

		// First request: admitted under throttled rate (RPM=2, TPM=12).
		lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
		if failure != nil || lease == nil {
			t.Fatalf("expected throttled admission, got lease=%v failure=%+v", lease, failure)
		}
		if store.lastRateRPM != 2 || store.lastRateTPM != 12 {
			t.Fatalf("expected scaled throttled rate (2 RPM, 12 TPM), got (%d RPM, %d TPM)", store.lastRateRPM, store.lastRateTPM)
		}
		dailyThr := adm.BudgetThrottles(limits.DimensionDailyCost)
		if dailyThr != 1 {
			t.Fatalf("expected daily throttle counter = 1, got %d", dailyThr)
		}
		if !strings.Contains(logBuf.String(), "budget exhausted; admitting request under throttled rate limits") || !strings.Contains(logBuf.String(), `"throttle_percent":25`) {
			t.Fatalf("expected structured warning log for throttled admission, got %q", logBuf.String())
		}

		// Second request: throttled capacity is full -> 429 rate_limit_exceeded!
		store.rateDenied = true
		req.Cost.RequestID = uuid.NewString()
		lease2, failure2 := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
		if lease2 != nil || failure2 == nil || failure2.Status != 429 || failure2.Code != "rate_limit_exceeded" {
			t.Fatalf("expected 429 rate_limit_exceeded when throttled capacity fills, got lease=%v failure=%+v", lease2, failure2)
		}
	})

	t.Run("aggregate budget in throttle mode enforces fallback RPM/TPM on cost exhaustion", func(t *testing.T) {
		t.Parallel()
		store := &throttleTestStore{costDenied: true, costDimension: limits.DimensionMonthlyCost, rateDenyAfter: 1}
		adm := newThrottleTestAdmission(t, store, nil)
		projectID := uuid.NewString()
		caller := authority.Authority{
			ID:        uuid.NewString(),
			LookupID:  "agg_key",
			ProjectID: &projectID,
			Policy:    authority.KeyPolicy{},
			ProjectBudget: &authority.BudgetPolicy{
				MonthlyCostLimit:          new("100"),
				EnforcementMode:           "throttle",
				ThrottlePercent:           new(20),
				ThrottleRequestsPerMinute: new(int64(4)),
				ThrottleTokensPerMinute:   new(int64(400)),
			},
		}

		req := KeyRequest{
			Tokens: 10,
			TTL:    time.Minute,
			Cost:   CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"},
		}
		lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
		if failure != nil || lease == nil {
			t.Fatalf("expected aggregate throttled admission, got lease=%v failure=%+v", lease, failure)
		}
		if store.lastRateRPM != 4 || store.lastRateTPM != 400 {
			t.Fatalf("expected fallback rate (4 RPM, 400 TPM), got (%d RPM, %d TPM)", store.lastRateRPM, store.lastRateTPM)
		}
		monthlyThr := adm.BudgetThrottles(limits.DimensionMonthlyCost)
		if monthlyThr != 1 {
			t.Fatalf("expected monthly throttle counter = 1, got %d", monthlyThr)
		}

		// Next request fills fallback capacity -> 429 rate_limit_exceeded.
		req.Cost.RequestID = uuid.NewString()
		lease2, failure2 := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
		if lease2 != nil || failure2 == nil || failure2.Status != 429 || failure2.Code != "rate_limit_exceeded" {
			t.Fatalf("expected 429 rate_limit_exceeded when aggregate fallback fills, got lease=%v failure=%+v", lease2, failure2)
		}
	})
}
