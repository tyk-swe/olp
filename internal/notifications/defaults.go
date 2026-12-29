package notifications

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type defaultRuleSpec struct {
	name  string
	event Event
}

var defaultInstallationRules = []defaultRuleSpec{
	{name: "Default provider error rate", event: EventProviderErrorRate},
	{name: "Default route latency", event: EventRouteLatency},
	{name: "Default model retirement", event: EventModelRetirement},
}

const defaultProjectSpendSpikeRuleName = "Default daily spend spike"

const seedInstallationRuleSQL = `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,enabled,etag,created_by,configuration,seeded_default)
 SELECT $1,$2,NULL,$3,NULL,true,$4,$5,$6::jsonb,true
 WHERE NOT EXISTS(SELECT 1 FROM olp.notification_rules WHERE event=$3 AND project_id IS NULL)`

const seedProjectRuleSQL = `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,enabled,etag,created_by,configuration,seeded_default)
 SELECT $1,$2,$3,$4,NULL,true,$5,$6,$7::jsonb,true
 WHERE NOT EXISTS(SELECT 1 FROM olp.notification_rules WHERE event=$4 AND project_id=$3)`

const deleteUnusedDefaultProjectRuleSQL = `DELETE FROM olp.notification_rules r
 WHERE r.project_id=$1
   AND r.event=$2
   AND r.name=$3 AND r.seeded_default
   AND r.destination_id IS NULL
   AND NOT EXISTS(SELECT 1 FROM olp.notification_deliveries d WHERE d.rule_id=r.id)
   AND NOT EXISTS(SELECT 1 FROM olp.alert_findings f WHERE f.rule_id=r.id)`

// Serialize with rulePlan so auto-seeding cannot push the evaluator over
// its global cap and prevent every active rule from running.
func availableRuleSlots(ctx context.Context, tx pgx.Tx) (int, error) {
	if err := database.Acquire(ctx, tx, database.Root("notification_rule_limit", "", database.Exclusive)); err != nil {
		return 0, err
	}
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM olp.notification_rules WHERE event=ANY($1)`, evaluatedEvents).Scan(&count)
	return EvaluatedRuleLimit - count, err
}

// SeedDefaultInstallationRules creates default in-app-only rules for high-signal
// installation-wide events when an installation completes initial setup.
func SeedDefaultInstallationRules(ctx context.Context, tx pgx.Tx, createdBy string) error {
	slots, err := availableRuleSlots(ctx, tx)
	if err != nil {
		return err
	}
	for _, spec := range defaultInstallationRules {
		if slots <= 0 {
			break
		}
		eventSpec, ok := LookupRuleEvent(spec.event)
		if !ok {
			continue
		}
		config, err := eventSpec.Normalize(json.RawMessage(`{}`))
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, seedInstallationRuleSQL, ids.New(), spec.name, string(spec.event), ids.New(), createdBy, config)
		if err != nil {
			return err
		}
		slots -= int(tag.RowsAffected())
	}
	return nil
}

// SeedDefaultProjectRules creates a default in-app-only spend.spike rule for a
// newly created project so operators receive daily spend spike alerts without
// configuring an external destination.
func SeedDefaultProjectRules(ctx context.Context, tx pgx.Tx, projectID, createdBy string) error {
	slots, err := availableRuleSlots(ctx, tx)
	if err != nil || slots <= 0 {
		return err
	}
	eventSpec, ok := LookupRuleEvent(EventSpendSpike)
	if !ok {
		return nil
	}
	config, err := eventSpec.Normalize(json.RawMessage(`{}`))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, seedProjectRuleSQL, ids.New(), defaultProjectSpendSpikeRuleName, projectID, string(EventSpendSpike), ids.New(), createdBy, config)
	return err
}

// DeleteUnusedDefaultProjectRules removes untouched default in-app project rules
// that have no delivery or alert history so deleting an empty project is not
// blocked by rules seeded automatically at project creation.
func DeleteUnusedDefaultProjectRules(ctx context.Context, tx pgx.Tx, projectID string) error {
	_, err := tx.Exec(ctx, deleteUnusedDefaultProjectRuleSQL, projectID, string(EventSpendSpike), defaultProjectSpendSpikeRuleName)
	return err
}
