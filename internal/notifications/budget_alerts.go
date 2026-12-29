package notifications

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/tyk-swe/olp/internal/platform/database"
)

const dueAlertSQL = `WITH current_windows(window_kind,window_id) AS (
 SELECT v.* FROM olp.budget_windows($2) b,LATERAL (VALUES('day',b.daily_id),('week',b.weekly_id),('month',b.monthly_id)) v
) SELECT r.id::text,r.project_id::text,r.subject_kind,r.subject_id::text,
 COALESCE(k.name,g.name,org.name,proj.name,CASE WHEN inst.id IS NOT NULL THEN 'Installation' END),
 r.window_kind,r.threshold_percent,cw.window_id,
 CASE WHEN COALESCE(k.effective_limits,g.effective_limits,inst.budget_policy,org.budget_policy,proj.budget_policy)->>'cost_basis'='charge'
  THEN COALESCE(kw.charged,gw.charged,aw.charged)
  ELSE COALESCE(kw.accrued,gw.accrued,aw.accrued) END::text AS accrued,
 ((COALESCE(k.effective_limits,g.effective_limits,inst.budget_policy,org.budget_policy,proj.budget_policy)->>(CASE r.window_kind WHEN 'day' THEN 'daily' WHEN 'week' THEN 'weekly' ELSE 'monthly' END||'_cost_limit'))::numeric
 +olp.active_budget_increase(COALESCE(a.id,r.subject_id),r.window_kind,cw.window_id,$2)
 +COALESCE(roll.rollover_credit,0))::text AS limit,
 COALESCE(d.enabled,false) AS has_destination
FROM olp.notification_rules r
LEFT JOIN olp.notification_destinations d ON d.id=r.destination_id
JOIN current_windows cw ON cw.window_kind=r.window_kind
LEFT JOIN olp.api_keys_with_limits k ON r.subject_kind='api_key' AND k.id=r.subject_id
LEFT JOIN olp.budget_groups_with_limits g ON r.subject_kind='budget_group' AND g.id=r.subject_id
LEFT JOIN olp.installation inst ON r.subject_kind='installation' AND inst.id=r.subject_id
LEFT JOIN olp.organizations org ON r.subject_kind='organization' AND org.id=r.subject_id
LEFT JOIN olp.projects proj ON r.subject_kind='project' AND proj.id=r.subject_id
LEFT JOIN olp.aggregate_budget_accounts a ON
 (r.subject_kind='installation' AND a.installation_id=r.subject_id)
 OR (r.subject_kind='organization' AND a.organization_id=r.subject_id)
 OR (r.subject_kind='project' AND a.project_id=r.subject_id AND a.attribution_key IS NULL)
LEFT JOIN olp.budget_window_rollovers roll ON roll.owner_id=COALESCE(a.id,r.subject_id)
 AND roll.window_kind=cw.window_kind AND roll.window_id=cw.window_id
LEFT JOIN olp.api_key_cost_windows kw ON kw.api_key_id=k.id AND kw.window_kind=cw.window_kind AND kw.window_id=cw.window_id
LEFT JOIN olp.budget_group_cost_windows gw ON gw.budget_group_id=g.id AND gw.window_kind=cw.window_kind AND gw.window_id=cw.window_id
LEFT JOIN olp.aggregate_cost_windows aw ON aw.account_id=a.id AND aw.window_kind=cw.window_kind AND aw.window_id=cw.window_id
WHERE r.event=$1 AND r.enabled AND (kw.window_id IS NOT NULL OR gw.window_id IS NOT NULL OR aw.window_id IS NOT NULL)`

const insertBudgetDeliverySQL = `INSERT INTO olp.notification_deliveries (id, rule_id, window_id, threshold_percent, accrued, limit_amount, currency, status, budget_subject_kind, budget_subject_id, budget_window_kind)
 VALUES ($1, $2, $3, $4, $5::numeric, $6::numeric, $7, 'pending', $8, $9, $10) ON CONFLICT DO NOTHING`

type dueAlert struct {
	ruleID         string
	projectID      *string
	subjectKind    string
	subjectID      string
	subjectName    *string
	windowKind     string
	threshold      int
	windowID       int64
	accrued        string
	limit          *string
	hasDestination bool
}

func thresholdEvidence(accrued string, limit *string, threshold int) (decimal.Decimal, decimal.Decimal, bool) {
	if limit == nil {
		return decimal.Decimal{}, decimal.Decimal{}, false
	}
	limitValue, err := decimal.NewFromString(*limit)
	if err != nil || !limitValue.IsPositive() {
		return decimal.Decimal{}, decimal.Decimal{}, false
	}
	accruedValue, err := decimal.NewFromString(accrued)
	if err != nil || accruedValue.IsNegative() {
		return decimal.Decimal{}, decimal.Decimal{}, false
	}
	return accruedValue, limitValue, accruedValue.Mul(decimal.NewFromInt(100)).
		Cmp(limitValue.Mul(decimal.NewFromInt(int64(threshold)))) >= 0
}

func (w *deliveryWorker) claimBudgetAlerts(ctx context.Context, tx pgx.Tx) (int, error) {
	now := w.Now()
	rows, err := tx.Query(ctx, dueAlertSQL, EventBudgetThreshold, now)
	if err != nil {
		return 0, err
	}
	alerts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dueAlert, error) {
		var a dueAlert
		err := row.Scan(&a.ruleID, &a.projectID, &a.subjectKind, &a.subjectID, &a.subjectName, &a.windowKind, &a.threshold, &a.windowID, &a.accrued, &a.limit, &a.hasDestination)
		return a, err
	})
	if err != nil {
		return 0, err
	}
	currency := w.currency(ctx, tx)
	claimed := 0
	for _, a := range alerts {
		accrued, limit, met := thresholdEvidence(a.accrued, a.limit, a.threshold)
		if !met {
			continue
		}
		evidence, err := marshalEvidence(map[string]any{
			"subject_kind":      a.subjectKind,
			"subject_id":        a.subjectID,
			"subject_name":      a.subjectName,
			"window_kind":       a.windowKind,
			"window_id":         a.windowID,
			"threshold_percent": a.threshold,
			"accrued":           accrued.String(),
			"limit":             limit.String(),
			"currency":          currency,
		})
		if err != nil {
			return 0, err
		}
		findingProject := a.projectID
		if findingProject == nil && a.subjectKind == "project" {
			findingProject = &a.subjectID
		}
		n, err := upsertAlertFinding(ctx, tx, alertFindingUpsert{
			id:          w.NewID(),
			ruleID:      a.ruleID,
			event:       EventBudgetThreshold,
			projectID:   findingProject,
			subject:     a.subjectKind + ":" + a.subjectID,
			incidentKey: "budget:" + a.ruleID + ":" + strconv.FormatInt(a.windowID, 10),
			evidence:    evidence,
			triggeredAt: now,
		})
		if err != nil {
			return 0, err
		}
		claimed += n
		if !a.hasDestination {
			continue
		}
		tag, err := tx.Exec(ctx, insertBudgetDeliverySQL,
			w.NewID(), a.ruleID, a.windowID, a.threshold, accrued.String(), limit.String(), currency, a.subjectKind, a.subjectID, a.windowKind)
		if err != nil {
			return 0, err
		}
		claimed += int(tag.RowsAffected())
	}
	return claimed, nil
}

func (w *deliveryWorker) currency(ctx context.Context, q database.Queryer) *string {
	var currency string
	err := q.QueryRow(ctx, notificationCurrencySQL).Scan(&currency)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		w.Log.Warn("budget alert currency lookup failed", "error", err)
	}
	if currency == "" {
		return nil
	}
	return &currency
}

const notificationCurrencySQL = `SELECT currency FROM olp.pricing_currency WHERE singleton`
