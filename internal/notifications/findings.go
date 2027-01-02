package notifications

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

type alertFindingUpsert struct {
	id          string
	ruleID      string
	event       Event
	projectID   *string
	subject     string
	incidentKey string
	evidence    []byte
	triggeredAt time.Time
}

type alertFindingResolution struct {
	ruleID      string
	incidentKey string
	evidence    []byte
	resolvedAt  time.Time
}

func marshalEvidence(evidence any) ([]byte, error) {
	if evidence == nil {
		return []byte(`{}`), nil
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return []byte(`{}`), nil
	}
	return raw, nil
}

func upsertAlertFinding(ctx context.Context, tx pgx.Tx, f alertFindingUpsert) (int, error) {
	tag, err := tx.Exec(ctx, upsertAlertFindingSQL,
		f.id, f.ruleID, string(f.event), f.projectID, f.subject, f.incidentKey, f.evidence, f.triggeredAt)
	return int(tag.RowsAffected()), err
}

type findingKey struct {
	ruleID      string
	incidentKey string
}

// dedupeFindings keeps the last entry for each rule/incident pair in first-seen order.
func dedupeFindings[T any](items []T, key func(T) findingKey) []T {
	deduped := make([]T, 0, len(items))
	index := make(map[findingKey]int, len(items))
	for _, item := range items {
		k := key(item)
		if pos, ok := index[k]; ok {
			deduped[pos] = item
			continue
		}
		index[k] = len(deduped)
		deduped = append(deduped, item)
	}
	return deduped
}

func upsertAlertFindings(ctx context.Context, tx pgx.Tx, findings []alertFindingUpsert) (int, error) {
	if len(findings) == 0 {
		return 0, nil
	}
	deduped := dedupeFindings(findings, func(f alertFindingUpsert) findingKey {
		return findingKey{ruleID: f.ruleID, incidentKey: f.incidentKey}
	})
	ids := make([]string, len(deduped))
	ruleIDs := make([]string, len(deduped))
	events := make([]string, len(deduped))
	projectIDs := make([]*string, len(deduped))
	subjects := make([]string, len(deduped))
	incidentKeys := make([]string, len(deduped))
	evidences := make([][]byte, len(deduped))
	triggeredAts := make([]time.Time, len(deduped))
	for i, f := range deduped {
		ids[i] = f.id
		ruleIDs[i] = f.ruleID
		events[i] = string(f.event)
		projectIDs[i] = f.projectID
		subjects[i] = f.subject
		incidentKeys[i] = f.incidentKey
		evidences[i] = f.evidence
		triggeredAts[i] = f.triggeredAt
	}
	tag, err := tx.Exec(ctx, upsertAlertFindingsSQL,
		ids, ruleIDs, events, projectIDs, subjects, incidentKeys, evidences, triggeredAts)
	return int(tag.RowsAffected()), err
}

func resolveAlertFindings(ctx context.Context, tx pgx.Tx, resolutions []alertFindingResolution) (int, error) {
	if len(resolutions) == 0 {
		return 0, nil
	}
	deduped := dedupeFindings(resolutions, func(r alertFindingResolution) findingKey {
		return findingKey{ruleID: r.ruleID, incidentKey: r.incidentKey}
	})
	ruleIDs := make([]string, len(deduped))
	incidentKeys := make([]string, len(deduped))
	evidences := make([][]byte, len(deduped))
	resolvedAts := make([]time.Time, len(deduped))
	for i, r := range deduped {
		ruleIDs[i] = r.ruleID
		incidentKeys[i] = r.incidentKey
		evidences[i] = r.evidence
		resolvedAts[i] = r.resolvedAt
	}
	tag, err := tx.Exec(ctx, resolveAlertFindingsSQL, ruleIDs, incidentKeys, evidences, resolvedAts)
	return int(tag.RowsAffected()), err
}

func findingProjectID(ruleProject *string, evidence any) *string {
	if ruleProject != nil {
		return ruleProject
	}
	switch e := evidence.(type) {
	case budgetExhaustedEvidence:
		return e.ProjectID
	case routeLatencyEvidence:
		return e.ProjectID
	case retirementEvidence:
		return e.ProjectID
	default:
		return nil
	}
}

const upsertAlertFindingSQL = `INSERT INTO olp.alert_findings(
 id,rule_id,event,project_id,subject,incident_key,status,evidence,etag,first_triggered_at,last_triggered_at,created_at,updated_at
) VALUES($1,$2,$3,$4,$5,$6,'open',$7::jsonb,uuidv7(),$8,$8,now(),now())
ON CONFLICT(rule_id,incident_key) DO UPDATE
SET evidence=EXCLUDED.evidence,
 last_triggered_at=GREATEST(olp.alert_findings.last_triggered_at,EXCLUDED.last_triggered_at),
 etag=uuidv7(),
 updated_at=now()
WHERE olp.alert_findings.status='open' AND olp.alert_findings.evidence IS DISTINCT FROM EXCLUDED.evidence`

const upsertAlertFindingsSQL = `INSERT INTO olp.alert_findings(
 id,rule_id,event,project_id,subject,incident_key,status,evidence,etag,first_triggered_at,last_triggered_at,created_at,updated_at
)
SELECT u.id,u.rule_id,u.event,u.project_id,u.subject,u.incident_key,'open',u.evidence,uuidv7(),u.triggered_at,u.triggered_at,now(),now()
FROM unnest($1::uuid[],$2::uuid[],$3::text[],$4::uuid[],$5::text[],$6::text[],$7::jsonb[],$8::timestamptz[])
 AS u(id,rule_id,event,project_id,subject,incident_key,evidence,triggered_at)
ON CONFLICT(rule_id,incident_key) DO UPDATE
SET evidence=EXCLUDED.evidence,
 last_triggered_at=GREATEST(olp.alert_findings.last_triggered_at,EXCLUDED.last_triggered_at),
 etag=uuidv7(),
 updated_at=now()`

const resolveAlertFindingsSQL = `UPDATE olp.alert_findings f
SET status='resolved',
 resolved_at=COALESCE(f.resolved_at,u.resolved_at),
 evidence=CASE WHEN u.evidence IS NOT NULL AND u.evidence <> '{}'::jsonb THEN f.evidence || u.evidence ELSE f.evidence END,
 etag=uuidv7(),
 updated_at=now()
FROM unnest($1::uuid[],$2::text[],$3::jsonb[],$4::timestamptz[])
 AS u(rule_id,incident_key,evidence,resolved_at)
WHERE f.rule_id=u.rule_id AND f.incident_key=u.incident_key AND f.status='open'`
