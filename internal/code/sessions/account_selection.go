package sessions

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/routing"
)

type codeCandidate struct {
	account       code.Account
	outcome       code.Candidate
	cooldownRetry *time.Time
}

type codeSelection struct {
	account    code.Account
	candidates []code.Candidate
}

func (s codeSelection) chosen() (code.Candidate, bool) {
	index := slices.IndexFunc(s.candidates, func(candidate code.Candidate) bool {
		return candidate.AccountID == s.account.ID
	})
	if index < 0 {
		return code.Candidate{}, false
	}
	return s.candidates[index], true
}

// codeAccount selects the pool account that serves an admission: an eligible
// one of the admission's providers, so its adapter serves the request's path
// and the gateway can reach it. It is the account id when given, else the
// first of tree that serves the model, else the first available account of an
// adapter no account of tree has. An account of tree serves only while no
// earlier one has its adapter, now or as the root's pins recorded it, since a
// republish can change or drop an account's connection; a selected account
// that is unavailable refuses the admission.
func codeAccount(ctx context.Context, tx pgx.Tx, in Admission, id, root string, tree []string) (codeSelection, error) {
	var none codeSelection
	if _, paid := in.Route.PaidTargets[in.Operation.Model]; paid {
		return none, code.Refuse(503, "code_account_unavailable")
	}
	required := []string{in.Operation.Model}
	if in.Operation.Name == "connect" {
		required = in.Route.Models
	}
	if id != "" && (in.Operation.Name == "connect" || in.Operation.Name == "connect_model") {
		required = []string{}
	}
	cooldownModels := func() []string {
		if in.Operation.Name != "connect" {
			return []string{in.Operation.Model}
		}
		if id != "" {
			return []string{}
		}
		return in.Route.Models
	}()
	requiredJSON, err := json.Marshal(required)
	if err != nil {
		return none, err
	}
	routeID, err := uuid.Parse(in.Route.ID)
	if err != nil {
		return none, err
	}
	rows, err := tx.Query(ctx, `SELECT a.id::text,a.project_id::text,live.provider_id::text,coalesce(a.credential_id::text,''),a.principal,live.models,a.name,a.enabled,a.etag::text,a.health,a.allowance,olp.code_account_available(a),(a.health IN ('unavailable','quota_limited') AND NOT coalesce(a.unavailable_until<=now(),false)),coalesce(array_position($6::text[],a.id::text),2147483647),pa.weight,a.unavailable_until,EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=ANY($10::text[]))),(SELECT max(cd.retry_at) FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=ANY($10::text[]))),a.extra_usage_enabled,a.cycle_anchor::text,coalesce(f.adapter,''),(SELECT count(*) FROM olp.code_attempts act WHERE act.account_id=a.id AND act.finished_at IS NULL AND act.operation<>'prewarm' AND act.created_at>now()-make_interval(secs=>$11)),(SELECT count(*) FROM olp.code_decisions d WHERE d.chosen_account_id=a.id AND d.created_at>now()-interval '60 seconds'),EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.observed_at>now()-interval '15 minutes')
		FROM olp.code_accounts a JOIN olp.code_pool_accounts pa ON pa.account_id=a.id
		JOIN olp.code_plan_accounts live ON live.revision_id=$7 AND live.account_id=a.id AND live.pool_id=pa.pool_id
		JOIN olp.code_route_revisions v ON v.id=$7 CROSS JOIN LATERAL (SELECT `+adapter.SQLAdapter("v.connections->(live.provider_id::text)")+` adapter) f
		WHERE pa.pool_id=$1 AND a.project_id=$2 AND ($4<>'' OR NOT a.draining)
		AND ($9::uuid IS NULL OR NOT EXISTS(SELECT 1 FROM olp.code_recovery_chain($9) rejected WHERE rejected.account_id=a.id AND rejected.nonexecution))
		AND live.models @> $3::jsonb AND ($4='' OR a.id::text=$4) AND live.provider_id::text=ANY($5::text[])
		AND NOT EXISTS(SELECT 1 FROM olp.code_accounts t WHERE t.id::text=ANY($6::text[])
			AND coalesce(array_position($6::text[],t.id::text)<array_position($6::text[],a.id::text),true)
			AND (`+adapter.SQLAdapter("v.connections->(coalesce(t.provider_id,t.runner_id)::text)")+` IS NOT DISTINCT FROM f.adapter
				OR EXISTS(SELECT 1 FROM olp.code_pins p WHERE p.root_id=nullif($8,'')::uuid AND p.account_id=t.id AND p.adapter IS NOT DISTINCT FROM f.adapter)))`,
		in.Route.PoolID, in.Route.ProjectID, requiredJSON, id, in.Providers, tree, in.Route.RevisionID, root, codeRecoveryExclusion(in.Recovery), cooldownModels, float64(generationLeaseSeconds))
	if err != nil {
		return none, err
	}
	now := time.Now().UTC()
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (codeCandidate, error) {
		var candidate codeCandidate
		var weight, activeInflight, recentActivity int64
		var cooling, recentCooldown bool
		var adapterName string
		if err := row.Scan(&candidate.account.ID, &candidate.account.ProjectID, &candidate.account.ProviderID, &candidate.account.CredentialID, &candidate.account.Principal, &candidate.account.Models, &candidate.account.Name, &candidate.account.Enabled, &candidate.account.ETag, &candidate.account.Health, &candidate.account.Allowance, &candidate.outcome.Available, &candidate.outcome.Cooldown, &candidate.outcome.Position, &weight, &candidate.account.UnavailableUntil, &cooling, &candidate.cooldownRetry, &candidate.account.ExtraUsageEnabled, &candidate.account.CycleAnchor, &adapterName, &activeInflight, &recentActivity, &recentCooldown); err != nil {
			return candidate, err
		}
		accountID, err := uuid.Parse(candidate.account.ID)
		if err != nil {
			return candidate, err
		}
		effectiveWeight := max(weight, 1) * 1000
		pressureTier := 0
		if adapterName == string(code.AdapterCodex) && candidate.outcome.Position == math.MaxInt32 {
			effectiveWeight, pressureTier = codexAccountSelectionMetrics(candidate.account, weight, activeInflight, recentActivity, recentCooldown, now)
		}
		outcome := code.Candidate{AccountID: candidate.account.ID, Available: candidate.outcome.Available && !cooling, Cooldown: candidate.outcome.Cooldown || cooling, Position: candidate.outcome.Position, PressureTier: pressureTier, Score: routing.Score(routeID, accountID, effectiveWeight, in.Operation.Name, "code", in.Operation.Model, []byte(in.APIKeyID+":"+in.Operation.Identity.Conversation))}
		return codeCandidate{account: candidate.account, outcome: outcome, cooldownRetry: candidate.cooldownRetry}, nil
	})
	if err != nil {
		return none, err
	}
	checkCapacity := codeGeneration(in.Operation.Name) || id == "" && root == ""
	chosen, outcomes, err := chooseCodeAccount(ctx, tx, checkCapacity, candidates)
	if err != nil {
		return none, err
	}
	if !chosen.Eligible() {
		return unavailableCodeAccount(chosen, candidates, outcomes, now)
	}
	index := slices.IndexFunc(candidates, func(candidate codeCandidate) bool {
		return candidate.account.ID == chosen.AccountID
	})
	return codeSelection{account: candidates[index].account, candidates: outcomes}, nil
}

func codexAccountSelectionMetrics(account code.Account, baseWeight, activeInflight, recentActivity int64, recentCooldown bool, now time.Time) (effectiveWeight int64, pressureTier int) {
	bw := max(baseWeight, 1)
	w := float64(bw)
	minRemaining, hasAllowance := minCodexRemainingPercent(account.Allowance, now)
	if hasAllowance && minRemaining <= 10 {
		pressureTier += 2
	}
	if activeInflight >= bw*2 {
		pressureTier++
	}
	scaled := w * 1000.0
	switch {
	case !hasAllowance:
		scaled *= 0.75
	case minRemaining >= 50:
		scaled *= 0.5 + 0.5*(minRemaining/100.0)
	default:
		scaled *= max(0.05, minRemaining/100.0)
	}
	scaled /= 1.0 + 2.0*(float64(max(activeInflight, 0))/w)
	scaled /= 1.0 + 0.35*(float64(max(recentActivity, 0))/w)
	if recentCooldown {
		scaled *= 0.5
	}
	return max(int64(math.Round(scaled)), 1), pressureTier
}

func minCodexRemainingPercent(allowance *code.Allowance, now time.Time) (float64, bool) {
	if allowance == nil || len(allowance.Windows) == 0 {
		return 0, false
	}
	type windowKey struct {
		limitID string
		window  string
	}
	freshest := make(map[windowKey]code.AllowanceWindow, len(allowance.Windows))
	for _, w := range allowance.Windows {
		if w.Unit != code.AllowanceUnitPercent {
			continue
		}
		key := windowKey{limitID: w.LimitID, window: w.Window}
		prev, ok := freshest[key]
		if !ok || w.ObservedAt.After(prev.ObservedAt) {
			freshest[key] = w
		}
	}
	var minRemaining float64
	found := false
	for _, w := range freshest {
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			continue
		}
		if !found || w.RemainingPercent < minRemaining {
			minRemaining = w.RemainingPercent
			found = true
		}
	}
	return minRemaining, found
}

func unavailableCodeAccount(chosen code.Candidate, candidates []codeCandidate, outcomes []code.Candidate, now time.Time) (codeSelection, error) {
	if len(candidates) == 0 {
		return codeSelection{}, code.Refuse(503, "code_account_unavailable")
	}
	if slices.ContainsFunc(outcomes, func(c code.Candidate) bool { return c.Position == chosen.Position && c.Busy }) {
		return codeSelection{candidates: outcomes}, codeAccountBusy()
	}
	deadlines := slices.Collect(func(yield func(*time.Time) bool) {
		for _, candidate := range candidates {
			if candidate.outcome.Position != chosen.Position {
				continue
			}
			if candidate.account.Health == "deactivated" || (candidate.account.Health == "unavailable" || candidate.account.Health == "quota_limited") && candidate.account.UnavailableUntil == nil {
				if !yield(nil) {
					return
				}
				continue
			}
			unavailableUntil := func() *time.Time {
				if candidate.account.Health == "unavailable" || candidate.account.Health == "quota_limited" {
					return candidate.account.UnavailableUntil
				}
				return nil
			}()
			if !yield(code.BlockingDeadline(now, unavailableUntil, candidate.cooldownRetry, candidate.account.Allowance)) {
				return
			}
		}
	})
	return codeSelection{candidates: outcomes}, &code.Refusal{Status: 503, Code: "code_account_unavailable", RetryAt: code.EarliestRecovery(now, deadlines...)}
}
