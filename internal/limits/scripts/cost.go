package scripts

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

var (
	ErrDurableMissing      = fmt.Errorf("durable debit projection is missing: %w", limits.ErrUninitializedCost)
	ErrStaleDurableVersion = errors.New("durable debit projection version is stale")
)

type CostCaps struct {
	Owner     limits.Owner
	Daily     string
	Weekly    string
	Monthly   string
	Total     string
	Duration  time.Duration
	Increases string
}

func BudgetCaps(b limits.CostBudget) CostCaps {
	duration, _ := limits.ParseBudgetDuration(ptr.Value(b.BudgetDuration))
	return CostCaps{
		Owner: b.Owner, Daily: ptr.Value(b.Daily), Weekly: ptr.Value(b.Weekly), Monthly: ptr.Value(b.Monthly),
		Total: ptr.Value(b.Total), Duration: duration, Increases: b.Increases,
	}
}

type CostHold struct {
	Owner   limits.Owner
	LeaseID string
}

type Durable struct {
	Version int64
	Open    string
	Blocked bool
}

type costKeys struct{ day, month, pending, expiry, week, durable, total string }

func (r Runner) costKeys(owner limits.Owner) costKeys {
	prefix := r.Key("{" + limits.SimpleUUID(owner.ID) + "}:" + string(owner.Basis.Normalized()))
	return costKeys{
		day: prefix + ":day", month: prefix + ":month", pending: prefix + ":pending",
		expiry: prefix + ":expiry", week: prefix + ":week", durable: prefix + ":durable",
		total: prefix + ":total",
	}
}

func (k costKeys) windows(durable bool) []string {
	keys := []string{k.day, k.month, k.pending, k.expiry, k.week}
	if durable {
		keys = append(keys, k.durable)
	}
	return append(keys, k.total)
}

func (r Runner) costCall(c CostCaps, amount, leaseID string, ttl time.Duration) call {
	calendar := ""
	if c.Total != "" {
		calendar = strconv.FormatInt(c.Duration.Milliseconds(), 10)
		if c.Duration == 0 {
			calendar = "until:" + strconv.FormatInt(limits.LifetimeWindowEnd.UnixMilli(), 10)
		}
	}
	return call{script: reserveCost, keys: r.costKeys(c.Owner).windows(true), args: []string{
		c.Daily, c.Monthly, amount, leaseID, strconv.FormatInt(ttl.Milliseconds(), 10), c.Weekly, c.Increases, c.Total, calendar,
	}}
}

func (r Runner) ReserveCost(ctx context.Context, c CostCaps, amount, leaseID string, ttl time.Duration) error {
	return r.decided(ctx, r.costCall(c, amount, leaseID, ttl), c.Owner.Basis)
}

func (r Runner) ReserveCostCall(c CostCaps, amount, leaseID string, ttl time.Duration) Call {
	return Call{
		call:   r.costCall(c, amount, leaseID, ttl),
		decode: func(value any) error { return decodeCost(value, c.Owner.Basis) },
	}
}

// VerifyCostCall judges a durable debit whose exposure is already installed.
// bounded says the debit's own bound is above zero and so part of that
// exposure, which may then fill a limit exactly. A zero bound adds nothing and
// is refused at an exhausted limit, as ReserveCost refuses it.
func (r Runner) VerifyCostCall(c CostCaps, bounded bool) Call {
	amount := "0"
	if bounded {
		amount = "verify"
	}
	return Call{
		call:   r.costCall(c, amount, "", 0),
		decode: func(value any) error { return decodeCost(value, c.Owner.Basis) },
	}
}

func (r Runner) CheckCost(ctx context.Context, c CostCaps) error {
	return r.decided(ctx, r.costCall(c, "check", "", 0), c.Owner.Basis)
}

func (r Runner) decided(ctx context.Context, c call, basis limits.Basis) error {
	value, err := r.run(ctx, c)
	if err != nil {
		return err
	}
	return decodeCost(value, basis)
}

func decodeCost(value any, basis limits.Basis) error {
	items, _ := value.([]any)
	h, ok := decodeHead(items, costResponseVersion)
	if !ok || len(items) != headFields {
		return limits.ErrUnexpectedResponse
	}
	failed := h.status == -1 && h.retry == 0
	switch {
	case h.status == 1 && h.detail == "ok" && h.retry == 0:
		return nil
	case h.status == 0:
		return costExceeded(h, basis)
	case failed && h.detail == "uninitialized_durable_cost_state":
		return ErrDurableMissing
	case failed && (h.detail == "unsettled_durable_cost_state" || h.detail == "uninitialized_daily_cost_state" ||
		h.detail == "uninitialized_monthly_cost_state" || h.detail == "uninitialized_weekly_cost_state" ||
		h.detail == "uninitialized_total_cost_state"):
		return limits.ErrUninitializedCost
	case failed && malformedCost(h.detail):
		return limits.ErrMalformedState
	default:
		return limits.ErrUnexpectedResponse
	}
}

func malformedCost(detail string) bool {
	switch detail {
	case "malformed_durable_cost_state", "malformed_daily_cost_state", "malformed_monthly_cost_state", "malformed_weekly_cost_state", "malformed_total_cost_state":
		return true
	default:
		return false
	}
}

var costWindows = [...]struct {
	dimension limits.Dimension
	longest   int64
}{
	{limits.DimensionDailyCost, 3 * dayMS},
	{limits.DimensionWeeklyCost, 9 * dayMS},
	{limits.DimensionMonthlyCost, maxMonthMS},
	{limits.DimensionTotalCost, limits.MaxCounter},
}

func costExceeded(h head, basis limits.Basis) error {
	for _, window := range costWindows {
		name := string(window.dimension)
		if (h.detail == name || h.detail == name+"_estimate") && h.retry <= window.longest {
			if h.retry == 0 {
				if window.dimension != limits.DimensionTotalCost {
					return limits.ErrUnexpectedResponse
				}
				return &limits.ExceededError{
					Dimension: window.dimension, Basis: basis, Estimate: h.detail != name,
					NoRetry: true,
				}
			}
			return &limits.ExceededError{
				Dimension: window.dimension, Basis: basis, Estimate: h.detail != name,
				RetryAfter: time.Duration(h.retry) * time.Millisecond,
			}
		}
	}
	return limits.ErrUnexpectedResponse
}

const installSnapshotBatchSize = 256

func (r Runner) SettleCostCall(h CostHold, amount string, grace time.Duration) Call {
	keys := r.costKeys(h.Owner)
	return Call{
		call: call{script: settleCost, keys: []string{keys.pending, keys.expiry},
			args: []string{h.LeaseID, amount, strconv.FormatInt(grace.Milliseconds(), 10)}},
		decode: decodeSettleCost,
	}
}

func decodeSettleCost(value any) error {
	f, ok := decodeFlags(value)
	if !ok || f.second != 0 || f.status != 1 || f.detail != "ok" || f.first != 0 && f.first != 1 {
		return limits.ErrUnexpectedResponse
	}
	return nil
}

func (r Runner) SettleCost(ctx context.Context, h CostHold, amount string, grace time.Duration) error {
	c := r.SettleCostCall(h, amount, grace)
	value, err := r.run(ctx, c.call)
	if err != nil {
		return err
	}
	return c.decode(value)
}

func (r Runner) snapshotCall(s limits.Snapshot, durable *Durable) call {
	return call{
		script: reconcileCost,
		keys:   r.costKeys(limits.Owner{ID: s.OwnerID, Basis: s.Basis}).windows(durable != nil),
		args:   snapshotArgs(s, durable),
	}
}

func decodeInstalled(value any) (limits.Installed, error) {
	f, ok := decodeFlags(value)
	switch {
	case ok && f.status == 1 && f.detail == "ok" && (f.first == 0 || f.first == 1) && (f.second == 0 || f.second == 1):
		return limits.Installed{Daily: f.first == 1, Monthly: f.second == 1}, nil
	case ok && f.status == -1 && f.first == 0 && f.second == 0 && f.detail == "stale_durable_version":
		return limits.Installed{}, ErrStaleDurableVersion
	case ok && f.status == -1 && f.first == 0 && f.second == 0 && malformedCost(f.detail):
		return limits.Installed{}, limits.ErrMalformedState
	default:
		return limits.Installed{}, limits.ErrUnexpectedResponse
	}
}

func (r Runner) InstallSnapshotCall(s limits.Snapshot, durable *Durable) (Call, error) {
	if err := s.Validate(); err != nil {
		return Call{}, err
	}
	if durable != nil && (durable.Version < 0 || durable.Version > limits.MaxCounter || !limits.ValidDecimal(durable.Open)) {
		return Call{}, &limits.InvalidRequestError{Reason: "a durable projection needs a version and an open amount"}
	}
	return Call{
		call: r.snapshotCall(s, durable),
		decode: func(value any) error {
			_, err := decodeInstalled(value)
			return err
		},
	}, nil
}

func (r Runner) InstallSnapshot(ctx context.Context, s limits.Snapshot, durable *Durable) (limits.Installed, error) {
	if err := s.Validate(); err != nil {
		return limits.Installed{}, err
	}
	if durable != nil && (durable.Version < 0 || durable.Version > limits.MaxCounter || !limits.ValidDecimal(durable.Open)) {
		return limits.Installed{}, &limits.InvalidRequestError{Reason: "a durable projection needs a version and an open amount"}
	}
	value, err := r.run(ctx, r.snapshotCall(s, durable))
	if err != nil {
		return limits.Installed{}, err
	}
	return decodeInstalled(value)
}

func (r Runner) InstallSnapshots(ctx context.Context, snapshots []limits.Snapshot) ([]limits.Installed, []error) {
	installed := make([]limits.Installed, len(snapshots))
	errs := make([]error, len(snapshots))
	if len(snapshots) == 0 {
		return installed, errs
	}
	if len(snapshots) == 1 {
		installed[0], errs[0] = r.InstallSnapshot(ctx, snapshots[0], nil)
		return installed, errs
	}
	validIndices := make([]int, 0, len(snapshots))
	validCalls := make([]call, 0, len(snapshots))
	for i, s := range snapshots {
		if err := s.Validate(); err != nil {
			errs[i] = err
			continue
		}
		validIndices = append(validIndices, i)
		validCalls = append(validCalls, r.snapshotCall(s, nil))
	}
	for start := 0; start < len(validCalls); start += installSnapshotBatchSize {
		end := min(start+installSnapshotBatchSize, len(validCalls))
		replies := r.runAll(ctx, validCalls[start:end])
		for offset, answer := range replies {
			idx := validIndices[start+offset]
			if answer.err != nil {
				errs[idx] = wrapServiceError(answer.err)
				continue
			}
			installed[idx], errs[idx] = decodeInstalled(answer.value)
		}
	}
	return installed, errs
}

func snapshotArgs(s limits.Snapshot, durable *Durable) []string {
	requestID := ""
	if s.RequestID != "" {
		requestID = limits.HyphenatedUUID(s.RequestID)
	}
	w := s.Windows
	args := []string{
		strconv.FormatInt(w.DailyID, 10), s.DailyAccrued, strconv.FormatInt(w.MonthlyID, 10), s.MonthlyAccrued,
		strconv.FormatInt(s.UnpricedAttempts, 10), requestID, strconv.FormatInt(w.WeeklyID, 10), s.WeeklyAccrued,
		strconv.FormatInt(w.DailyStart.UnixMilli(), 10), strconv.FormatInt(w.DailyEnd.UnixMilli(), 10),
		strconv.FormatInt(w.MonthlyStart.UnixMilli(), 10), strconv.FormatInt(w.MonthlyEnd.UnixMilli(), 10),
		strconv.FormatInt(w.WeeklyStart.UnixMilli(), 10), strconv.FormatInt(w.WeeklyEnd.UnixMilli(), 10),
	}
	if durable != nil {
		args = append(args, strconv.FormatInt(durable.Version, 10), durable.Open, switchArg(durable.Blocked))
	}
	if w.HasTotal {
		args = append(args,
			strconv.FormatInt(w.TotalID, 10), s.TotalAccrued,
			strconv.FormatInt(w.TotalStart.UnixMilli(), 10), strconv.FormatInt(w.TotalEnd.UnixMilli(), 10),
		)
	} else {
		args = append(args, "", "", "", "")
	}
	args = append(args, switchArg(s.ForceReset))
	revision := ""
	if w.HasTotal && !w.TotalReconciledAt.IsZero() {
		revision = strconv.FormatInt(w.TotalReconciledAt.UnixMicro(), 10)
	}
	args = append(args, revision)
	// Debit refreshes and event deltas only project accrued spend. An
	// omitted adjustment must leave a current window's credit intact.
	if !s.ForceReset && s.DailyRolloverCredit == "" && s.WeeklyRolloverCredit == "" && s.MonthlyRolloverCredit == "" && s.TotalRolloverCredit == "" {
		return args
	}
	args = append(args,
		rolloverCreditArg(s.DailyRolloverCredit),
		rolloverCreditArg(s.MonthlyRolloverCredit),
		rolloverCreditArg(s.WeeklyRolloverCredit),
		rolloverCreditArg(s.TotalRolloverCredit),
	)
	return args
}

func rolloverCreditArg(raw string) string {
	if raw == "" {
		return "0"
	}
	return raw
}

type SupplyQuery struct {
	Lookups []string
	Caps    []CostCaps
}

type SupplyAnswer struct {
	Usage []UsageAnswer
	Caps  []error
}

type UsageAnswer struct {
	Usage Usage
	Err   error
}

func (r Runner) Supply(ctx context.Context, q SupplyQuery) SupplyAnswer {
	calls := make([]call, 0, len(q.Lookups)+len(q.Caps))
	for _, lookup := range q.Lookups {
		calls = append(calls, r.usageCall(lookup))
	}
	for _, caps := range q.Caps {
		calls = append(calls, r.costCall(caps, "check", "", 0))
	}
	replies := r.runAll(ctx, calls)
	usage := make([]UsageAnswer, len(q.Lookups))
	for index := range q.Lookups {
		usage[index] = UsageAnswer{Err: replies[index].err}
		if replies[index].err == nil {
			usage[index].Usage, usage[index].Err = decodeUsage(replies[index].value)
		}
	}
	decisions := make([]error, len(q.Caps))
	for index, caps := range q.Caps {
		answer := replies[len(q.Lookups)+index]
		decisions[index] = answer.err
		if answer.err == nil {
			decisions[index] = decodeCost(answer.value, caps.Owner.Basis)
		}
	}
	return SupplyAnswer{Usage: usage, Caps: decisions}
}
