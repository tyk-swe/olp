package quota

import (
	"context"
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

type attributionRateStore struct {
	costDenied   bool
	rateDenied   bool
	deniedDim    string
	rateCalls    int
	costCalls    int
	lastRateKey  string
	lastRateRPM  int64
	lastRateTPM  int64
	lastRateConc int64
}

func (s *attributionRateStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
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

func (s *attributionRateStore) Do(_ context.Context, a ...string) (any, error) {
	key := a[3]
	if !strings.HasSuffix(key, ":rate") {
		s.costCalls++
		if s.costDenied {
			return []any{int64(1), int64(0), string(limits.DimensionDailyCost), int64(2000), int64(1), int64(1)}, nil
		}
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(1)}, nil
	}
	// Refund command has 6 args after key+numkeys.
	if len(a[5:]) == 6 {
		return int64(1), nil
	}
	// Reserve rate command: a[3]=rateKey, a[4]=concKey, a[5]=rpm, a[6]=tpm, a[7]=tokens, a[8]=conc
	s.rateCalls++
	s.lastRateKey = key
	if rpm, err := strconv.ParseInt(a[5], 10, 64); err == nil {
		s.lastRateRPM = rpm
	}
	if tpm, err := strconv.ParseInt(a[6], 10, 64); err == nil {
		s.lastRateTPM = tpm
	}
	if conc, err := strconv.ParseInt(a[8], 10, 64); err == nil {
		s.lastRateConc = conc
	}
	if s.rateDenied {
		dim := s.deniedDim
		if dim == "" {
			dim = "rpm"
		}
		return []any{int64(2), int64(0), dim, int64(1500), int64(1), int64(0)}, nil
	}
	return []any{int64(2), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
}

func TestAttributionStandaloneRateLimitsAdmission(t *testing.T) {
	t.Parallel()

	t.Run("enforces rate-only attribution RPM, TPM, and concurrency via ab_ lookup without cost reservation", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			deniedDim   string
			wantMessage string
		}{
			{"rpm", "rpm", "The project attribution requests per minute limit was exceeded."},
			{"tpm", "tpm", "The project attribution tokens per minute limit was exceeded."},
			{"concurrency", "concurrency", "The project attribution concurrency limit was exceeded."},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := &attributionRateStore{rateDenied: true, deniedDim: tc.deniedDim}
				adm := newAttributionAdmission(t, store)
				projectID := uuid.NewString()
				caller := authority.Authority{
					ID:          uuid.NewString(),
					LookupID:    "key_attr_only",
					ProjectID:   &projectID,
					Attribution: map[string]string{"tenant": "acme"},
					ProjectAttributionBudgets: authority.AttributionBudgets{
						"tenant": {
							"acme": {
								RequestsPerMinute: new(int64(60)),
								TokensPerMinute:   new(int64(100000)),
								MaxConcurrency:    new(int64(4)),
							},
						},
					},
				}

				lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), KeyRequest{
					Tokens: 500,
					TTL:    time.Minute,
					Cost:   CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"},
				})
				if lease != nil || failure == nil {
					t.Fatalf("expected 429 failure, got lease=%v failure=%+v", lease, failure)
				}
				if failure.Status != 429 || failure.Code != "rate_limit_exceeded" {
					t.Fatalf("expected 429 rate_limit_exceeded, got %+v", failure)
				}
				if failure.Param == nil || *failure.Param != "attribution_budgets.tenant.acme" {
					t.Fatalf("expected param attribution_budgets.tenant.acme, got %v", failure.Param)
				}
				if failure.Message != tc.wantMessage {
					t.Fatalf("message = %q, want %q", failure.Message, tc.wantMessage)
				}
				if store.costCalls != 0 {
					t.Fatalf("expected 0 cost calls for rate-only attribution policy, got %d", store.costCalls)
				}
				if !strings.Contains(store.lastRateKey, "{ab_") {
					t.Fatalf("expected ab_ lookup key, got %q", store.lastRateKey)
				}
				if store.lastRateRPM != 60 || store.lastRateTPM != 100000 || store.lastRateConc != 4 {
					t.Fatalf("expected (60, 100000, 4), got (%d, %d, %d)", store.lastRateRPM, store.lastRateTPM, store.lastRateConc)
				}
			})
		}
	})

	t.Run("fails fast with request_exceeds_token_limit when estimated tokens exceed attribution TPM", func(t *testing.T) {
		t.Parallel()
		store := &attributionRateStore{}
		adm := newAttributionAdmission(t, store)
		projectID := uuid.NewString()
		caller := authority.Authority{
			ID:          uuid.NewString(),
			LookupID:    "key_attr_tpm",
			ProjectID:   &projectID,
			Attribution: map[string]string{"tenant": "acme"},
			ProjectAttributionBudgets: authority.AttributionBudgets{
				"tenant": {
					"acme": {
						TokensPerMinute: new(int64(1000)),
					},
				},
			},
		}

		lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), KeyRequest{
			Tokens: 1500,
			TTL:    time.Minute,
		})
		if lease != nil || failure == nil {
			t.Fatalf("expected validation failure, got lease=%v failure=%+v", lease, failure)
		}
		if failure.Status != 400 || failure.Code != "request_exceeds_token_limit" {
			t.Fatalf("expected 400 request_exceeds_token_limit, got %+v", failure)
		}
		if failure.Message != "This request exceeds the project attribution token limit." {
			t.Fatalf("unexpected message: %q", failure.Message)
		}
		if store.rateCalls != 0 || store.costCalls != 0 {
			t.Fatalf("expected fast-fail before Valkey calls, got rateCalls=%d costCalls=%d", store.rateCalls, store.costCalls)
		}
	})

	t.Run("combined cost and base rate scales base RPM/TPM by throttle_percent after budget exhaustion", func(t *testing.T) {
		t.Parallel()
		store := &attributionRateStore{costDenied: true}
		adm := newAttributionAdmission(t, store)
		projectID := uuid.NewString()
		caller := authority.Authority{
			ID:          uuid.NewString(),
			LookupID:    "key_attr_throttle",
			ProjectID:   &projectID,
			Attribution: map[string]string{"feature": "batch"},
			ProjectAttributionBudgets: authority.AttributionBudgets{
				"feature": {
					"batch": {
						DailyCostLimit:    new("50"),
						RequestsPerMinute: new(int64(120)),
						TokensPerMinute:   new(int64(4000)),
						EnforcementMode:   "throttle",
						ThrottlePercent:   new(25), // 120 -> 30 RPM, 4000 -> 1000 TPM
					},
				},
			},
		}

		req := KeyRequest{
			Tokens: 100,
			TTL:    time.Minute,
			Cost:   CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"},
		}
		lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
		if failure != nil || lease == nil {
			t.Fatalf("expected throttled admission, got lease=%v failure=%+v", lease, failure)
		}
		if store.lastRateRPM != 30 || store.lastRateTPM != 1000 {
			t.Fatalf("expected throttled rates (30 RPM, 1000 TPM), got (%d RPM, %d TPM)", store.lastRateRPM, store.lastRateTPM)
		}

		// When throttled capacity fills, rejection message identifies throttled rate limit.
		store.rateDenied = true
		store.deniedDim = "rpm"
		req.Cost.RequestID = uuid.NewString()
		lease2, failure2 := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
		if lease2 != nil || failure2 == nil || failure2.Status != 429 || failure2.Code != "rate_limit_exceeded" {
			t.Fatalf("expected 429 rate_limit_exceeded, got lease=%v failure=%+v", lease2, failure2)
		}
		if failure2.Param == nil || *failure2.Param != "attribution_budgets.feature.batch" {
			t.Fatalf("expected param attribution_budgets.feature.batch, got %v", failure2.Param)
		}
		if failure2.Message != "The project attribution throttled rate limit was exceeded." {
			t.Fatalf("unexpected throttled rejection message: %q", failure2.Message)
		}
		if got := BudgetBoundary(failure2); got != "" {
			t.Fatalf("expected BudgetBoundary to ignore rate_limit_exceeded, got %q", got)
		}
	})
}

func newAttributionAdmission(t *testing.T, store *attributionRateStore) *Admission {
	t.Helper()
	runner, err := scripts.NewRunner(store, "quota")
	if err != nil {
		t.Fatal(err)
	}
	return NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailOpen }, discard)
}
