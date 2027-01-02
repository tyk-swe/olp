package scripts

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
)

type scripted struct {
	mu     sync.Mutex
	asked  [][]string
	answer func(args []string) (any, error)
}

func (c *scripted) Do(_ context.Context, args ...string) (any, error) {
	c.mu.Lock()
	c.asked = append(c.asked, slices.Clone(args))
	c.mu.Unlock()
	return c.answer(args)
}

func (c *scripted) commands() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

func (c *scripted) Pipeline(ctx context.Context, commands ...[]string) ([]any, error) {
	replies := make([]any, len(commands))
	for i, command := range commands {
		value, err := c.Do(ctx, command...)
		if err != nil {
			replies[i] = err
		} else {
			replies[i] = value
		}
	}
	return replies, nil
}

const (
	rateReplyVersion = int64(2)
	testWindow       = int64(29_823_060)
	owner            = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
)

type allowance struct{ requestLimit, requestRemaining, tokenLimit, tokenRemaining, resetMS int64 }

func headReply(status int64, detail string, retry, window, expiry int64) []any {
	return []any{rateReplyVersion, status, detail, retry, window, expiry}
}

func rateReply(status int64, detail string, retry, window, expiry int64, a allowance) []any {
	return append(headReply(status, detail, retry, window, expiry), a.requestLimit, a.requestRemaining, a.tokenLimit, a.tokenRemaining, a.resetMS)
}

func TestReserveRateReportsStaleMembership(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(&scripted{answer: func([]string) (any, error) {
		return headReply(-1, "stale_membership", 0, testWindow, 0), nil
	}}, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.ReserveRate(t.Context(), RateReservation{
		Lookup: "sg_lookup_abc", LeaseID: "lease", TokensPerMinute: 1000, Tokens: 5,
		TTL: time.Second, Member: "member", Generation: 3,
	})
	if !errors.Is(err, limits.ErrStaleMembership) {
		t.Fatalf("stale membership answer = %v, want ErrStaleMembership", err)
	}
}

func TestReserveRateRejectsMalformedResponses(t *testing.T) {
	t.Parallel()
	both := allowance{requestLimit: 10, requestRemaining: 4, tokenLimit: 1000, tokenRemaining: 900, resetMS: 30_000}
	requestsOnly := allowance{requestLimit: 10, requestRemaining: 4, resetMS: 30_000}
	granted := func(mutate func(items []any)) []any {
		items := rateReply(1, "ok", 0, testWindow, 0, both)
		mutate(items)
		return items
	}
	rejected := func(detail string, retry int64, a allowance) []any {
		return rateReply(0, detail, retry, testWindow, 0, a)
	}
	reserving := func(t *testing.T, value any) (RateGrant, error) {
		runner, err := NewRunner(&scripted{answer: func([]string) (any, error) { return value, nil }}, "olp:test")
		if err != nil {
			t.Fatal(err)
		}
		return runner.ReserveRate(t.Context(), RateReservation{Lookup: "lookup_one_abc", LeaseID: "lease", RequestsPerMinute: 10, TokensPerMinute: 1000, Tokens: 5, TTL: time.Second, Stated: true})
	}
	if grant, err := reserving(t, granted(func([]any) {})); err != nil || grant.Rate.RequestRemaining != 4 || grant.Rate.TokenRemaining != 900 {
		t.Fatalf("a well-formed grant = %+v, %v", grant, err)
	}
	for _, test := range []struct {
		name  string
		value any
	}{
		{"the version before the allowance", []any{int64(1), int64(1), "ok", int64(0), testWindow, int64(0)}},
		{"the version before the allowance with the allowance", granted(func(items []any) { items[0] = int64(1) })},
		{"a later version", granted(func(items []any) { items[0] = int64(3) })},
		{"granted with retry hint", granted(func(items []any) { items[3] = int64(1) })},
		{"granted without a window", granted(func(items []any) { items[4] = int64(0) })},
		{"rejection without retry hint", rejected("rpm", 0, allowance{requestLimit: 10, resetMS: 0})},
		{"retry beyond the window", rejected("rpm", 60_001, allowance{requestLimit: 10, resetMS: 60_001})},
		{"rejection without a window", rateReply(0, "rpm", 1, 0, 0, allowance{requestLimit: 10, resetMS: 1})},
		{"rejection that leased concurrency", rateReply(0, "rpm", 1, testWindow, 1, allowance{requestLimit: 10, resetMS: 1})},
		{"unknown dimension", rejected("unknown", 1, allowance{requestLimit: 10, resetMS: 1})},
		{"unknown status", rateReply(2, "ok", 0, testWindow, 0, both)},
		{"malformed state with a retry hint", headReply(-1, "malformed_rate_state", 1, testWindow, 0)},
		{"malformed state without a window", headReply(-1, "malformed_rate_state", 0, 0, 0)},
		{"malformed state that states an allowance", rateReply(-1, "malformed_rate_state", 0, testWindow, 0, both)},
		{"malformed state that states an empty allowance", rateReply(-1, "malformed_rate_state", 0, testWindow, 0, allowance{})},
		{"script failure with a window", headReply(-1, "invalid_arguments", 0, testWindow, 0)},
		{"script failure that states an allowance", rateReply(-1, "invalid_server_time", 0, 0, 0, allowance{resetMS: 1})},
		{"script failure that states an empty allowance", rateReply(-1, "invalid_arguments", 0, 0, 0, allowance{})},
		{"unknown failure", headReply(-1, "unknown", 0, 0, 0)},
		{"a grant that does not state the allowance it was asked for", headReply(1, "ok", 0, testWindow, 0)},
		{"a rejection that does not state the allowance it was asked for", headReply(0, "rpm", 30_000, testWindow, 0)},
		{"counter beyond the Lua range", granted(func(items []any) { items[4] = limits.MaxCounter + 1 })},
		{"negative window", granted(func(items []any) { items[4] = int64(-1) })},
		{"a window that never ends", rateReply(1, "ok", 0, limits.MaxCounter/60_000, 0, both)},
		{"remaining beyond the Lua range", granted(func(items []any) { items[7] = limits.MaxCounter + 1 })},
		{"negative remaining", granted(func(items []any) { items[7] = int64(-1) })},
		{"negative limit", granted(func(items []any) { items[6] = int64(-1) })},
		{"string where an integer belongs", granted(func(items []any) { items[0] = "2" })},
		{"string where the limit belongs", granted(func(items []any) { items[6] = "10" })},
		{"integer where a string belongs", granted(func(items []any) { items[2] = int64(0) })},
		{"request remaining above its limit", granted(func(items []any) { items[7] = int64(11) })},
		{"token remaining above its limit", granted(func(items []any) { items[9] = int64(1001) })},
		{"request remaining of an unlimited dimension", rateReply(1, "ok", 0, testWindow, 0, allowance{tokenLimit: 1000, requestRemaining: 1, tokenRemaining: 900, resetMS: 30_000})},
		{"token remaining of an unlimited dimension", rateReply(1, "ok", 0, testWindow, 0, allowance{requestLimit: 10, requestRemaining: 4, tokenRemaining: 1, resetMS: 30_000})},
		{"a granted request that left a request limit untouched", granted(func(items []any) { items[7] = int64(10) })},
		{"a granted request that left a token limit untouched", granted(func(items []any) { items[9] = int64(1000) })},
		{"a window that is over", granted(func(items []any) { items[10] = int64(0) })},
		{"a window beyond a minute", granted(func(items []any) { items[10] = int64(60_001) })},
		{"a window of nothing limited", rateReply(1, "ok", 0, testWindow, 0, allowance{resetMS: 30_000})},
		{"requests exhausted with requests left", rejected("rpm", 30_000, both)},
		{"requests exhausted without a request limit", rejected("rpm", 30_000, allowance{tokenLimit: 1000, tokenRemaining: 900, resetMS: 30_000})},
		{"tokens exhausted without a token limit", rejected("tpm", 30_000, requestsOnly)},
		{"requests exhausted with another retry hint", rejected("rpm", 29_000, allowance{requestLimit: 10, resetMS: 30_000})},
		{"tokens exhausted with another retry hint", rejected("tpm", 29_000, both)},
		{"short array", rateReply(1, "ok", 0, testWindow, 0, both)[:10]},
		{"long array", append(rateReply(1, "ok", 0, testWindow, 0, both), int64(0))},
		{"empty array", []any{}},
		{"nil array", []any(nil)},
		{"not an array", int64(1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := reserving(t, test.value); !errors.Is(err, limits.ErrUnexpectedResponse) {
				t.Fatalf("ReserveRate(%v) error = %v, want ErrUnexpectedResponse", test.value, err)
			}
		})
	}
}

func TestUsageReportsTheSplitCounters(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(&scripted{answer: func([]string) (any, error) {
		return []any{int64(3), int64(90), int64(2), int64(70), int64(20)}, nil
	}}, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	usage, err := runner.Usage(t.Context(), "lookup_one_abc")
	want := Usage{RequestsThisMinute: 3, TokensThisMinute: 90, ConcurrentRequests: 2, InputTokensThisMinute: 70, OutputTokensThisMinute: 20}
	if err != nil || usage != want {
		t.Fatalf("Usage = %+v, %v; want %+v", usage, err, want)
	}
	short, err := NewRunner(&scripted{answer: func([]string) (any, error) {
		return []any{int64(3), int64(90), int64(2)}, nil
	}}, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := short.Usage(t.Context(), "lookup_one_abc"); !errors.Is(err, limits.ErrUnexpectedResponse) {
		t.Fatalf("Usage with a three-counter reply = %v, want ErrUnexpectedResponse", err)
	}
}

func TestSupplyLoadsMissingScripts(t *testing.T) {
	t.Parallel()
	refusal := errors.New("NOSCRIPT No matching script. Please use EVAL.")
	client := &scripted{answer: func(command []string) (any, error) {
		if command[0] == "EVALSHA" {
			return nil, refusal
		}
		return []any{int64(1), int64(1), "ok", int64(0), int64(20_000), int64(24_000)}, nil
	}}
	runner, err := NewRunner(client, "test")
	if err != nil {
		t.Fatal(err)
	}
	answer := runner.Supply(t.Context(), SupplyQuery{Caps: []CostCaps{{Owner: limits.Owner{ID: owner, Kind: limits.OwnerSupply, Basis: limits.BasisCost}, Daily: "1"}}})
	if len(answer.Caps) != 1 || answer.Caps[0] != nil {
		t.Fatalf("available cap with an uncached script = %v", answer.Caps)
	}
	if commands := client.commands(); len(commands) != 2 || commands[0][0] != "EVALSHA" || commands[1][0] != "EVAL" {
		t.Fatalf("missing script was not loaded: %v", commands)
	}
}

func TestSnapshotsInstallOnTheirOwnBasis(t *testing.T) {
	t.Parallel()
	server := &scripted{answer: func([]string) (any, error) { return []any{int64(1), int64(1), "ok", int64(1), int64(1)}, nil }}
	runner, err := NewRunner(server, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	snapshot := limits.Snapshot{
		Basis: limits.BasisCharge, OwnerID: owner,
		Windows: limits.Windows{
			DailyID: 1, DailyStart: day, DailyEnd: day.Add(24 * time.Hour),
			WeeklyID: 1, WeeklyStart: day, WeeklyEnd: day.Add(7 * 24 * time.Hour),
			MonthlyID: 2, MonthlyStart: day, MonthlyEnd: day.AddDate(0, 1, 0),
		},
		DailyAccrued: "0.5", WeeklyAccrued: "0.5", MonthlyAccrued: "0.6",
		RequestID: "0192CF87-D4AB-7F2E-A8B1-C2D3E4F50608",
	}
	installed, err := runner.InstallSnapshot(t.Context(), snapshot, nil)
	if err != nil || !installed.Daily || !installed.Monthly {
		t.Fatalf("InstallSnapshot = %+v, %v", installed, err)
	}
	joined := ""
	for _, command := range server.commands() {
		joined += strings.Join(command, " ")
	}
	if !strings.Contains(joined, ":charge:day") || strings.Contains(joined, ":cost:day") {
		t.Fatalf("the snapshot installed on %q, want the charge counters", joined)
	}
}

func TestInstallSnapshotDecodesStaleDurableVersion(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	snapshot := limits.Snapshot{
		Basis: limits.BasisCost, OwnerID: owner,
		Windows: limits.Windows{
			DailyID: 1, DailyStart: day, DailyEnd: day.Add(24 * time.Hour),
			WeeklyID: 1, WeeklyStart: day, WeeklyEnd: day.Add(7 * 24 * time.Hour),
			MonthlyID: 2, MonthlyStart: day, MonthlyEnd: day.AddDate(0, 1, 0),
		},
		DailyAccrued: "0.5", WeeklyAccrued: "0.5", MonthlyAccrued: "0.6",
	}
	durable := &Durable{Version: 3, Open: "1.0"}

	for _, tc := range []struct {
		name   string
		detail string
		want   error
	}{
		{name: "stale durable version", detail: "stale_durable_version", want: ErrStaleDurableVersion},
		{name: "invalid arguments", detail: "invalid_arguments", want: limits.ErrUnexpectedResponse},
		{name: "malformed durable state", detail: "malformed_durable_cost_state", want: limits.ErrMalformedState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &scripted{answer: func([]string) (any, error) {
				return []any{int64(1), int64(-1), tc.detail, int64(0), int64(0)}, nil
			}}
			runner, err := NewRunner(server, "olp:test")
			if err != nil {
				t.Fatal(err)
			}
			_, err = runner.InstallSnapshot(t.Context(), snapshot, durable)
			if !errors.Is(err, tc.want) {
				t.Fatalf("InstallSnapshot(%s) error = %v, want %v", tc.detail, err, tc.want)
			}
		})
	}
}

func TestScriptComposition(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name            string
		composed        script
		rawBody         string
		wantSafeInt     bool
		wantCurrentTime bool
		wantCostPending bool
	}{
		{name: "reserve_limits", composed: reserveLimits, rawBody: reserveLimitsSource, wantSafeInt: true},
		{name: "reconcile_limits", composed: reconcileLimits, rawBody: reconcileLimitsSource, wantSafeInt: true},
		{name: "refund_limits", composed: refundLimits, rawBody: refundLimitsSource, wantSafeInt: true},
		{name: "release_concurrency", composed: releaseConcurrency, rawBody: releaseConcurrencySource},
		{name: "reserve_cost", composed: reserveCost, rawBody: reserveCostSource, wantSafeInt: true, wantCurrentTime: true, wantCostPending: true},
		{name: "reconcile_cost", composed: reconcileCost, rawBody: reconcileCostSource, wantSafeInt: true, wantCurrentTime: true, wantCostPending: true},
		{name: "settle_cost", composed: settleCost, rawBody: settleCostSource, wantSafeInt: true, wantCurrentTime: true, wantCostPending: true},
		{name: "provider_usage", composed: providerUsage, rawBody: providerUsageSource, wantSafeInt: true},
		{name: "provider_cooldown", composed: providerCooldown, rawBody: providerCooldownSource},
		{name: "sync_membership", composed: syncMembership, rawBody: syncMembershipSource, wantSafeInt: true},
	}

	wantCount := func(included bool) int {
		if included {
			return 1
		}
		return 0
	}

	staleMarkers := []string{"BEGIN cost_pending", "END cost_pending", "a Go test enforces it"}
	for _, marker := range staleMarkers {
		if strings.Contains(costPendingFragment, marker) {
			t.Fatalf("cost_pending.lua still contains stale comment marker %q", marker)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sum := sha1.Sum([]byte(tc.composed.source))
			wantDigest := hex.EncodeToString(sum[:])
			if tc.composed.digest != wantDigest {
				t.Fatalf("digest = %q, want %q", tc.composed.digest, wantDigest)
			}

			var parts []string
			if tc.wantSafeInt {
				parts = append(parts, safeUnsignedIntegerFragment)
			}
			if tc.wantCurrentTime {
				parts = append(parts, currentTimeFragment)
			}
			if tc.wantCostPending {
				parts = append(parts, costPendingFragment)
			}
			parts = append(parts, tc.rawBody)
			rebuilt := newScript(parts...)
			if rebuilt != tc.composed {
				t.Fatalf("rebuilt script differs from package-level script: digest %q vs %q", rebuilt.digest, tc.composed.digest)
			}

			if !tc.wantSafeInt && !tc.wantCurrentTime && !tc.wantCostPending && tc.composed.source != tc.rawBody {
				t.Fatalf("minimal script %s includes unexpected extra content", tc.name)
			}

			for _, fragment := range []struct {
				name    string
				content string
				want    int
			}{
				{"safe_unsigned_integer", safeUnsignedIntegerFragment, wantCount(tc.wantSafeInt)},
				{"current_time", currentTimeFragment, wantCount(tc.wantCurrentTime)},
				{"cost_pending", costPendingFragment, wantCount(tc.wantCostPending)},
			} {
				if got := strings.Count(tc.composed.source, fragment.content); got != fragment.want {
					t.Fatalf("fragment %s appears %d times in composed %s, want %d", fragment.name, got, tc.name, fragment.want)
				}
			}

			for _, helper := range []struct {
				signature string
				want      int
			}{
				{"local MAX_SAFE_INTEGER_TEXT =", wantCount(tc.wantSafeInt)},
				{"local function is_safe_unsigned_integer(", wantCount(tc.wantSafeInt)},
				{"local function parse_safe_unsigned_integer(", wantCount(tc.wantSafeInt)},
				{"local function unsigned(", 0},
				{"local function current_time(", wantCount(tc.wantCurrentTime)},
				{"local function pending_total(", wantCount(tc.wantCostPending)},
			} {
				if got := strings.Count(tc.composed.source, helper.signature); got != helper.want {
					t.Fatalf("helper %q appears %d times in composed %s, want %d", helper.signature, got, tc.name, helper.want)
				}
				if got := strings.Count(tc.rawBody, helper.signature); got != 0 {
					t.Fatalf("raw %s.lua defines %q inline (%d times); must come from shared fragment", tc.name, helper.signature, got)
				}
			}

			for _, marker := range staleMarkers {
				if strings.Contains(tc.composed.source, marker) {
					t.Fatalf("composed %s still contains stale comment marker %q", tc.name, marker)
				}
			}
		})
	}
}

func TestDecodeCostLifetimeNoRetryAndResettingTTL(t *testing.T) {
	t.Parallel()

	t.Run("permanent lifetime total_cost exhaustion sets NoRetry and zero RetryAfter", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			detail   string
			estimate bool
		}{
			{detail: "total_cost", estimate: false},
			{detail: "total_cost_estimate", estimate: true},
		} {
			err := decodeCost([]any{int64(1), int64(0), tc.detail, int64(0), int64(1), int64(2)}, limits.BasisCost)
			exceeded, ok := errors.AsType[*limits.ExceededError](err)
			if !ok {
				t.Fatalf("decodeCost(%s, retry=0) = %v, want *limits.ExceededError", tc.detail, err)
			}
			if exceeded.Dimension != limits.DimensionTotalCost || !exceeded.NoRetry || exceeded.RetryAfter != 0 || exceeded.Estimate != tc.estimate {
				t.Fatalf("decodeCost(%s, retry=0) = %+v, want DimensionTotalCost NoRetry=true RetryAfter=0 Estimate=%v", tc.detail, exceeded, tc.estimate)
			}
		}
	})

	t.Run("pending-lease contention and resetting total_cost keep positive RetryAfter without NoRetry", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			detail  string
			retryMS int64
			want    time.Duration
		}{
			{name: "pending-lease contention", detail: "total_cost_estimate", retryMS: 1000, want: time.Second},
			{name: "resetting custom-duration window", detail: "total_cost", retryMS: 3_600_000, want: time.Hour},
		} {
			err := decodeCost([]any{int64(1), int64(0), tc.detail, tc.retryMS, int64(1), int64(2)}, limits.BasisCost)
			exceeded, ok := errors.AsType[*limits.ExceededError](err)
			if !ok {
				t.Fatalf("%s: decodeCost = %v, want *limits.ExceededError", tc.name, err)
			}
			if exceeded.NoRetry || exceeded.RetryAfter != tc.want {
				t.Fatalf("%s: exceeded = %+v, want NoRetry=false RetryAfter=%v", tc.name, exceeded, tc.want)
			}
		}
	})

	t.Run("zero retry on resetting cost windows is rejected as unexpected response", func(t *testing.T) {
		t.Parallel()
		for _, detail := range []string{"daily_cost", "daily_cost_estimate", "weekly_cost", "weekly_cost_estimate", "monthly_cost", "monthly_cost_estimate"} {
			err := decodeCost([]any{int64(1), int64(0), detail, int64(0), int64(1), int64(2)}, limits.BasisCost)
			if !errors.Is(err, limits.ErrUnexpectedResponse) {
				t.Fatalf("decodeCost(%s, retry=0) = %v, want ErrUnexpectedResponse", detail, err)
			}
		}
	})
}

func TestVerifyCostCallAndInstallSnapshotCallPipeline(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	w := limits.Windows{
		DailyID: 1, DailyStart: day, DailyEnd: day.Add(24 * time.Hour),
		WeeklyID: 1, WeeklyStart: day, WeeklyEnd: day.Add(7 * 24 * time.Hour),
		MonthlyID: 2, MonthlyStart: day, MonthlyEnd: day.AddDate(0, 1, 0),
	}
	snap1 := limits.Snapshot{
		OwnerID: owner, Basis: limits.BasisCost, Windows: w,
		DailyAccrued: "0.1", WeeklyAccrued: "0.1", MonthlyAccrued: "0.1",
	}
	snap2 := limits.Snapshot{
		OwnerID: owner, Basis: limits.BasisCharge, Windows: w,
		DailyAccrued: "0.2", WeeklyAccrued: "0.2", MonthlyAccrued: "0.2",
	}

	t.Run("InstallSnapshotCall validates snapshot and durable", func(t *testing.T) {
		t.Parallel()
		runner, err := NewRunner(&scripted{answer: func([]string) (any, error) { return nil, nil }}, "olp:test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.InstallSnapshotCall(limits.Snapshot{}, nil); err == nil {
			t.Fatal("expected error for invalid snapshot")
		}
		if _, err := runner.InstallSnapshotCall(snap1, &Durable{Version: -1, Open: "0"}); err == nil {
			t.Fatal("expected error for negative durable version")
		}
		if _, err := runner.InstallSnapshotCall(snap1, &Durable{Version: 1, Open: "not-a-number"}); err == nil {
			t.Fatal("expected error for invalid durable open amount")
		}
	})

	t.Run("RunCalls pipelines InstallSnapshotCall and decodes stale version", func(t *testing.T) {
		t.Parallel()
		var pipelineCount int
		client := &scripted{answer: func(args []string) (any, error) {
			if strings.Contains(strings.Join(args, " "), ":charge:day") {
				return []any{int64(1), int64(-1), "stale_durable_version", int64(0), int64(0)}, nil
			}
			return []any{int64(1), int64(1), "ok", int64(1), int64(1)}, nil
		}}
		wrapped := &pipelineCountingCommander{scripted: client, onPipeline: func() { pipelineCount++ }}
		runner, err := NewRunner(wrapped, "olp:test")
		if err != nil {
			t.Fatal(err)
		}
		c1, err := runner.InstallSnapshotCall(snap1, &Durable{Version: 2, Open: "0.5"})
		if err != nil {
			t.Fatal(err)
		}
		c2, err := runner.InstallSnapshotCall(snap2, &Durable{Version: 2, Open: "0.5"})
		if err != nil {
			t.Fatal(err)
		}
		errs := runner.RunCalls(t.Context(), []Call{c1, c2})
		if pipelineCount != 1 {
			t.Fatalf("pipeline calls = %d, want 1", pipelineCount)
		}
		if len(errs) != 2 || errs[0] != nil || !errors.Is(errs[1], ErrStaleDurableVersion) {
			t.Fatalf("RunCalls(InstallSnapshotCall) = %v, want [nil, ErrStaleDurableVersion]", errs)
		}
	})

	t.Run("RunCalls pipelines VerifyCostCall and decodes ok, exceeded, and durable missing", func(t *testing.T) {
		t.Parallel()
		var pipelineCount int
		client := &scripted{answer: func(args []string) (any, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, ":charge:day"):
				return []any{int64(1), int64(0), "daily_cost", int64(5000), int64(1), int64(2)}, nil
			case strings.Contains(joined, "0192cf87d4ab7f2ea8b1c2d3e4f50608"):
				return []any{int64(1), int64(-1), "uninitialized_durable_cost_state", int64(0), int64(1), int64(2)}, nil
			default:
				return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(2)}, nil
			}
		}}
		wrapped := &pipelineCountingCommander{scripted: client, onPipeline: func() { pipelineCount++ }}
		runner, err := NewRunner(wrapped, "olp:test")
		if err != nil {
			t.Fatal(err)
		}
		calls := []Call{
			runner.VerifyCostCall(CostCaps{Owner: limits.Owner{ID: owner, Basis: limits.BasisCost}, Daily: "1"}, true),
			runner.VerifyCostCall(CostCaps{Owner: limits.Owner{ID: owner, Basis: limits.BasisCharge}, Daily: "1"}, true),
			runner.VerifyCostCall(CostCaps{Owner: limits.Owner{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608", Basis: limits.BasisCost}, Daily: "1"}, true),
		}
		errs := runner.RunCalls(t.Context(), calls)
		if pipelineCount != 1 {
			t.Fatalf("pipeline calls = %d, want 1", pipelineCount)
		}
		if len(errs) != 3 {
			t.Fatalf("len(errs) = %d, want 3", len(errs))
		}
		if errs[0] != nil {
			t.Fatalf("errs[0] = %v, want nil", errs[0])
		}
		if exceeded, ok := errors.AsType[*limits.ExceededError](errs[1]); !ok || exceeded.Dimension != limits.DimensionDailyCost || exceeded.Basis != limits.BasisCharge {
			t.Fatalf("errs[1] = %v, want daily_cost ExceededError on charge basis", errs[1])
		}
		if !errors.Is(errs[2], ErrDurableMissing) {
			t.Fatalf("errs[2] = %v, want ErrDurableMissing", errs[2])
		}
	})
}

type pipelineCountingCommander struct {
	*scripted
	onPipeline func()
}

func (p *pipelineCountingCommander) Pipeline(ctx context.Context, commands ...[]string) ([]any, error) {
	if p.onPipeline != nil {
		p.onPipeline()
	}
	return p.scripted.Pipeline(ctx, commands...)
}
