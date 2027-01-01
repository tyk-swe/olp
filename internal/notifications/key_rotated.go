package notifications

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

const keyRotatedRulesSQL = `SELECT r.id::text, COALESCE(d.enabled,false)
 FROM olp.notification_rules r
 LEFT JOIN olp.notification_destinations d ON d.id=r.destination_id
 WHERE r.event=$1 AND r.enabled
   AND (r.project_id IS NULL OR ($2::uuid IS NOT NULL AND r.project_id=$2::uuid))`

const insertKeyRotatedDeliverySQL = `INSERT INTO olp.notification_deliveries (id, rule_id, event, dedup_key, payload, status)
 VALUES ($1, $2, $3, $4, $5, 'pending')
 ON CONFLICT (rule_id, dedup_key, resolved) WHERE dedup_key IS NOT NULL DO NOTHING`

// KeyRotated is the metadata-only payload emitted when automatic key rotation
// succeeds. It intentionally never carries any plaintext API key secret.
type KeyRotated struct {
	APIKeyID         string     `json:"api_key_id"`
	APIKeyName       string     `json:"api_key_name"`
	ProjectID        *string    `json:"project_id"`
	LookupID         string     `json:"lookup_id"`
	RotatedAt        time.Time  `json:"rotated_at"`
	OverlapExpiresAt *time.Time `json:"overlap_expires_at,omitempty"`
	ClaimExpiresAt   *time.Time `json:"claim_expires_at,omitempty"`
}

func subscribedKeyRotatedRules(ctx context.Context, tx pgx.Tx, projectID *string) ([]subscribedRule, error) {
	rows, err := tx.Query(ctx, keyRotatedRulesSQL, EventKeyRotated, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (subscribedRule, error) {
		var r subscribedRule
		err := row.Scan(&r.id, &r.hasDestination)
		return r, err
	})
}

func NotifyKeyRotated(ctx context.Context, tx pgx.Tx, event KeyRotated) error {
	rules, err := subscribedKeyRotatedRules(ctx, tx, event.ProjectID)
	if err != nil || len(rules) == 0 {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	rotatedAt := event.RotatedAt
	if rotatedAt.IsZero() {
		rotatedAt = time.Now().UTC()
	}
	for _, rule := range rules {
		incidentKey := "key_rotated:" + rule.id + ":" + event.APIKeyID + ":" + event.LookupID
		if _, err := upsertAlertFinding(ctx, tx, alertFindingUpsert{
			id:          ids.New(),
			ruleID:      rule.id,
			event:       EventKeyRotated,
			projectID:   event.ProjectID,
			subject:     event.APIKeyID,
			incidentKey: incidentKey,
			evidence:    payload,
			triggeredAt: rotatedAt,
		}); err != nil {
			return err
		}
		if !rule.hasDestination {
			continue
		}
		if _, err := tx.Exec(ctx, insertKeyRotatedDeliverySQL, ids.New(), rule.id, EventKeyRotated, incidentKey, payload); err != nil {
			return err
		}
	}
	return nil
}
