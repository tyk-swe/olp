package quota

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestDemandSplitsWhatAnAttemptMayConsume(t *testing.T) {
	t.Parallel()
	demand := DemandOf(estimate.Estimate{Input: 120})
	if demand != (TokenDemand{Input: 120, Total: 120}) {
		t.Fatalf("DemandOf = %+v, want 120 input and no output", demand)
	}
	if combined := CombinedDemand(45); combined.Total != 45 || combined.Output != 0 {
		t.Fatalf("CombinedDemand = %+v, want the scalar held as input", combined)
	}
}

func TestSettledAttemptUsageChargesUncachedInputAndActualOutput(t *testing.T) {
	t.Parallel()
	cached := int64(800)
	fact := &events.AttemptFact{Usage: &wire.Usage{
		InputTokens: 1000, OutputTokens: 25, TotalTokens: 1025, CachedInputTokens: &cached,
	}}
	got := SettledAttemptUsage(fact, TokenDemand{Input: 900, Output: 4096, Total: 4996})
	want := &admission.TokenUsage{Input: 200, Output: 25, Total: 1025, Credit: true}
	if got == nil || *got != *want {
		t.Fatalf("SettledAttemptUsage = %+v, want %+v", got, want)
	}
}

func TestSettledAttemptUsageKeepsTheReservationWhenBillingIsUncertain(t *testing.T) {
	t.Parallel()
	fact := &events.AttemptFact{BillingUncertain: true, Usage: &wire.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}}
	got := SettledAttemptUsage(fact, TokenDemand{Input: 900, Output: 100, Total: 1000})
	if got == nil || got.Credit || got.Total != 1000 {
		t.Fatalf("SettledAttemptUsage = %+v, want no credit and the reserved total held", got)
	}
	if settled := SettledAttemptUsage(&events.AttemptFact{}, TokenDemand{Input: 1}); settled != nil {
		t.Fatalf("SettledAttemptUsage without usage = %+v, want nil", settled)
	}
}

func TestGenerationDemandAlwaysHoldsAnOutputAllowance(t *testing.T) {
	t.Parallel()
	if got := GenerationDemand(120, 300, 1); got != (TokenDemand{Input: 120, Output: 300, Total: 420}) {
		t.Fatalf("GenerationDemand with a reply bound = %+v, want the bound held as output", got)
	}
	unbounded := GenerationDemand(120, 0, 0)
	if unbounded.Output != estimate.DefaultOutputTokens || unbounded.Total != unbounded.Input+unbounded.Output {
		t.Fatalf("GenerationDemand without a reply bound = %+v, want the default output allowance inside the total", unbounded)
	}
	if got := GenerationDemand(120, 300, 3); got != (TokenDemand{Input: 120, Output: 900, Total: 1020}) {
		t.Fatalf("GenerationDemand for three candidates = %+v, want the bound held once per candidate", got)
	}
	if got := GenerationDemand(1, estimate.MaxTokens, 2); got.Output != estimate.MaxTokens || got.Total != estimate.MaxTokens {
		t.Fatalf("GenerationDemand past the limiter's range = %+v, want it saturated", got)
	}
}

func TestMergeUsageAccumulatesOptionalSharesAndSaturatesOnOverflow(t *testing.T) {
	t.Parallel()
	base := wire.Usage{
		InputTokens:       10,
		OutputTokens:      5,
		TotalTokens:       15,
		CachedInputTokens: new(int64(4)),
		AudioInputTokens:  new(int64(estimate.MaxTokens)),
	}
	delta := wire.Usage{
		InputTokens:       20,
		OutputTokens:      7,
		TotalTokens:       27,
		CachedInputTokens: new(int64(6)),
		AudioInputTokens:  new(int64(9)),
		ImageOutputTokens: new(int64(3)),
		ReasoningTokens:   new(int64(2)),
	}
	merged := MergeUsage(base, delta)
	if merged.InputTokens != 30 || merged.OutputTokens != 12 || merged.TotalTokens != 42 {
		t.Fatalf("totals = (%d, %d, %d), want (30, 12, 42)", merged.InputTokens, merged.OutputTokens, merged.TotalTokens)
	}
	if merged.CachedInputTokens == nil || *merged.CachedInputTokens != 10 {
		t.Fatalf("CachedInputTokens = %v, want 10", merged.CachedInputTokens)
	}
	if merged.AudioInputTokens == nil || *merged.AudioInputTokens != estimate.MaxTokens {
		t.Fatalf("AudioInputTokens = %v, want saturated %d", merged.AudioInputTokens, estimate.MaxTokens)
	}
	if merged.ImageOutputTokens == nil || *merged.ImageOutputTokens != 3 {
		t.Fatalf("ImageOutputTokens = %v, want 3", merged.ImageOutputTokens)
	}
	if merged.ReasoningTokens == nil || *merged.ReasoningTokens != 2 {
		t.Fatalf("ReasoningTokens = %v, want 2", merged.ReasoningTokens)
	}
	if *base.CachedInputTokens != 4 {
		t.Fatalf("base.CachedInputTokens mutated to %d", *base.CachedInputTokens)
	}
}

type fakeQuotaCommander struct{}

func (fakeQuotaCommander) Do(_ context.Context, args ...string) (any, error) {
	if len(args) >= 4 && strings.HasSuffix(args[3], ":day") {
		return []any{int64(1), int64(1), "ok", int64(0), int64(20_000), int64(24_000)}, nil
	}
	if len(args) >= 4 && strings.HasSuffix(args[3], ":pending") {
		return []any{int64(1), int64(1), "ok", int64(1), int64(0)}, nil
	}
	return []any{int64(2), int64(1), "ok", int64(0), int64(5), int64(0)}, nil
}

func (f fakeQuotaCommander) Pipeline(ctx context.Context, commands ...[]string) ([]any, error) {
	replies := make([]any, len(commands))
	for i, cmd := range commands {
		v, err := f.Do(ctx, cmd...)
		if err != nil {
			replies[i] = err
		} else {
			replies[i] = v
		}
	}
	return replies, nil
}

func TestAdmissionBatchesPendingOwnerChecks(t *testing.T) {
	t.Parallel()
	runner, err := scripts.NewRunner(fakeQuotaCommander{}, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	lim := admission.NewDurable(runner, nil)
	adm := NewAdmission(lim, nil, nil, slog.New(slog.DiscardHandler))

	var costBatches [][]string
	var tokenBatches [][]string
	adm.PendingCostOwnersReady = func(_ context.Context, owners []string) error {
		costBatches = append(costBatches, slices.Clone(owners))
		return nil
	}
	adm.PendingTokenOwnersReady = func(_ context.Context, owners []string) error {
		tokenBatches = append(tokenBatches, slices.Clone(owners))
		return nil
	}

	const (
		keyID   = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
		groupID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
		projID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603"
		orgID   = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50604"
		instID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50605"
	)
	cap10 := "10"
	tpm := int64(1000)
	proj := projID
	org := orgID
	group := groupID
	auth := keyauthority.Authority{
		ID:                        keyID,
		LookupID:                  "lookup_one_abc",
		InstallationID:            instID,
		OrganizationID:            &org,
		ProjectID:                 &proj,
		BudgetGroupID:             &group,
		BudgetGroupTPM:            &tpm,
		BudgetGroupDailyCostLimit: &cap10,
		InstallationBudget:        &keyauthority.BudgetPolicy{DailyCostLimit: &cap10},
		OrganizationBudget:        &keyauthority.BudgetPolicy{DailyCostLimit: &cap10},
		ProjectBudget:             &keyauthority.BudgetPolicy{DailyCostLimit: &cap10},
		Policy: keyauthority.KeyPolicy{
			TokensPerMinute: &tpm,
			DailyCostLimit:  &cap10,
		},
	}

	lease, failure := adm.ReserveKey(t.Context(), auth, "", 50, time.Second)
	if failure != nil || lease == nil {
		t.Fatalf("ReserveKey = (%v, %v), want admitted lease", lease, failure)
	}
	if len(costBatches) != 1 || len(costBatches[0]) != 5 {
		t.Fatalf("costBatches = %v, want 1 batch of 5 owners", costBatches)
	}
	if len(tokenBatches) != 1 || len(tokenBatches[0]) != 2 {
		t.Fatalf("tokenBatches = %v, want 1 batch of 2 owners", tokenBatches)
	}

	tokenBatches = nil
	provider := &routing.Provider{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50610", Limits: &routing.Limits{TokensPerMinute: &tpm}}
	slot := &routing.Slot{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50611", Limits: routing.Limits{TokensPerMinute: &tpm}}
	res, refusal, skip := adm.ReserveTarget(t.Context(), provider, slot, CombinedDemand(10), time.Second, "", "", 0)
	if res == nil || refusal != nil || skip {
		t.Fatalf("ReserveTarget = (%v, %v, %v), want admitted reservation", res, refusal, skip)
	}
	if len(tokenBatches) != 1 || !slices.Equal(tokenBatches[0], []string{provider.ID, slot.ID}) {
		t.Fatalf("target tokenBatches = %v, want 1 batch of [provider, slot]", tokenBatches)
	}

	adm.PendingTokenOwnersReady = func(context.Context, []string) error { return errors.New("pending") }
	if _, _, skip := adm.ReserveTarget(t.Context(), provider, slot, CombinedDemand(10), time.Second, "", "", 0); !skip {
		t.Fatal("pending token owner did not skip target")
	}
}

func TestEndUserRejectionPrecedesPendingOwnerPrecheck(t *testing.T) {
	t.Parallel()
	runner, err := scripts.NewRunner(fakeQuotaCommander{}, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	adm := NewAdmission(admission.NewDurable(runner, nil), nil, nil, slog.New(slog.DiscardHandler))
	calls := 0
	adm.PendingCostOwnersReady = func(context.Context, []string) error {
		calls++
		return errors.New("pending")
	}
	cap10 := "10"
	const keyID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	const blockedDigest = "blocked-digest"
	base := keyauthority.Authority{
		ID:       keyID,
		LookupID: "lookup_one_abc",
		Policy: keyauthority.KeyPolicy{
			DailyCostLimit: &cap10,
			EndUserPolicy:  &keyauthority.EndUserPolicy{Blocked: []string{blockedDigest}},
		},
	}

	if _, failure := adm.ReserveKey(t.Context(), base, "", 50, time.Second); failure == nil || failure.Status != 400 || failure.Code != "invalid_end_user" {
		t.Fatalf("missing end user = %+v, want 400 invalid_end_user", failure)
	}
	blocked := base
	blocked.EndUserDigest = blockedDigest
	if _, failure := adm.ReserveKey(t.Context(), blocked, "", 50, time.Second); failure == nil || failure.Status != 403 || failure.Code != "end_user_blocked" {
		t.Fatalf("blocked end user = %+v, want 403 end_user_blocked", failure)
	}
	if calls != 0 {
		t.Fatalf("PendingCostOwnersReady called %d times for rejected end users, want 0", calls)
	}
}
