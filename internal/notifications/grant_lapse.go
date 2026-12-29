package notifications

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

const subscribedRulesSQL = `SELECT r.id::text, COALESCE(d.enabled,false) FROM olp.notification_rules r
 LEFT JOIN olp.notification_destinations d ON d.id=r.destination_id WHERE r.event=$1 AND r.enabled`

const insertGrantLapseDeliverySQL = `INSERT INTO olp.notification_deliveries (id, rule_id, credential_id, payload, status)
 VALUES ($1, $2, $3, $4, 'pending') ON CONFLICT DO NOTHING`

type subscribedRule struct {
	id             string
	hasDestination bool
}

func NotifyGrantLapsed(ctx context.Context, tx pgx.Tx, lapse GrantLapse) error {
	rows, err := tx.Query(ctx, subscribedRulesSQL, EventProviderGrantLapsed)
	if err != nil {
		return err
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (subscribedRule, error) {
		var r subscribedRule
		err := row.Scan(&r.id, &r.hasDestination)
		return r, err
	})
	if err != nil || len(rules) == 0 {
		return err
	}
	payload, err := json.Marshal(lapse)
	if err != nil {
		return err
	}
	triggeredAt := lapse.LapsedAt
	if triggeredAt.IsZero() {
		triggeredAt = time.Now().UTC()
	}
	for _, rule := range rules {
		if _, err := upsertAlertFinding(ctx, tx, alertFindingUpsert{
			id:          ids.New(),
			ruleID:      rule.id,
			event:       EventProviderGrantLapsed,
			projectID:   nil,
			subject:     lapse.ProviderID,
			incidentKey: "grant:" + rule.id + ":" + lapse.CredentialID,
			evidence:    payload,
			triggeredAt: triggeredAt,
		}); err != nil {
			return err
		}
		if !rule.hasDestination {
			continue
		}
		if _, err := tx.Exec(ctx, insertGrantLapseDeliverySQL, ids.New(), rule.id, lapse.CredentialID, payload); err != nil {
			return err
		}
	}
	return nil
}

type GrantLapse struct {
	CredentialID      string      `json:"credential_version_id"`
	CredentialVersion int         `json:"credential_version"`
	ObservedPrincipal *string     `json:"observed_principal"`
	ProviderID        string      `json:"provider_id"`
	ProviderName      string      `json:"provider_name"`
	LapsedAt          time.Time   `json:"lapsed_at"`
	CredentialSlots   []GrantSlot `json:"credential_slots"`
}

type GrantSlot struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
