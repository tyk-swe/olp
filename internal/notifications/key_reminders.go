package notifications

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const (
	rotationDueSQL    = `COALESCE(k.rotated_at,k.created_at)+make_interval(secs=>86400.0*(k.policy->>'rotation_interval_days')::int)`
	rotationActiveSQL = `k.policy->>'rotation_interval_days' IS NOT NULL AND (k.expires_at IS NULL OR k.expires_at>now())`
	autoRotateSQL     = `COALESCE((k.policy->>'auto_rotate')::boolean,false)`
	// Keys with auto_rotate enabled only emit advance-notice reminders while
	// rotation is still upcoming; once rotationDueSQL <= now(), the key
	// rotation worker rotates them and emits key.rotated instead of overdue
	// manual-rotation alerts.
	rotationReminderDueSQL = `NOT ` + autoRotateSQL + ` OR ` + rotationDueSQL + `>now()`
)

const keyDueSQL = `SELECT k.id,k.name,k.project_id,'expiry'::text AS reason,k.expires_at AS due_at,false AS auto_rotate
 FROM olp.api_keys k WHERE k.revoked_at IS NULL AND k.expires_at IS NOT NULL
 UNION ALL
 SELECT k.id,k.name,k.project_id,'rotation',` + rotationDueSQL + `,` + autoRotateSQL + `
 FROM olp.api_keys k WHERE k.revoked_at IS NULL AND ` + rotationActiveSQL + ` AND (` + rotationReminderDueSQL + `)`

const cancelSupersededRemindersSQL = `WITH due AS (` + keyDueSQL + `)
 UPDATE olp.notification_deliveries v SET status='cancelled',last_error_code='superseded'
 WHERE v.api_key_id IS NOT NULL AND v.status IN ('pending','failed') AND NOT EXISTS(
 SELECT 1 FROM due JOIN olp.notification_rules r ON r.subject_id=due.id
 WHERE r.id=v.rule_id AND r.event=$1 AND due.id=v.api_key_id AND due.reason=v.reason AND due.due_at=v.due_at)`

const resolveSupersededKeyFindingsSQL = `WITH due AS (` + keyDueSQL + `)
 UPDATE olp.alert_findings f SET status='resolved',resolved_at=COALESCE(f.resolved_at,now()),etag=uuidv7(),updated_at=now()
 WHERE f.event=$1 AND f.status='open' AND NOT EXISTS(
 SELECT 1 FROM due JOIN olp.notification_rules r ON r.id=f.rule_id
 WHERE r.event=$1 AND r.enabled AND r.subject_kind='api_key' AND r.subject_id=due.id
 AND r.project_id IS NOT DISTINCT FROM due.project_id
 AND f.incident_key=('key:'||r.id::text||':'||due.id::text||':'||due.reason||':'||to_char(due.due_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))
 AND due.due_at<=now()+make_interval(secs=>COALESCE((r.configuration->>'lead_time_seconds')::integer,86400)))`

const upsertDueKeyFindingsSQL = `WITH due AS (` + keyDueSQL + `)
 INSERT INTO olp.alert_findings(id,rule_id,event,project_id,subject,incident_key,status,evidence,etag,first_triggered_at,last_triggered_at,created_at,updated_at)
 SELECT uuidv7(),r.id,$1,due.project_id,due.id::text,
 'key:'||r.id::text||':'||due.id::text||':'||due.reason||':'||to_char(due.due_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
 'open',
 jsonb_build_object('api_key_id',due.id,'api_key_name',due.name,'project_id',due.project_id,'due_at',due.due_at,'reason',due.reason,'auto_rotate',due.auto_rotate),
 uuidv7(),now(),now(),now(),now()
 FROM due JOIN olp.notification_rules r ON r.event=$1 AND r.subject_kind='api_key' AND r.subject_id=due.id AND r.project_id IS NOT DISTINCT FROM due.project_id
 WHERE r.enabled AND due.due_at<=now()+make_interval(secs=>COALESCE((r.configuration->>'lead_time_seconds')::integer,86400))
 ON CONFLICT(rule_id,incident_key) DO UPDATE
 SET evidence=EXCLUDED.evidence,last_triggered_at=now(),etag=uuidv7(),updated_at=now(),status='open',resolved_at=NULL
 WHERE (olp.alert_findings.status='open' AND olp.alert_findings.evidence IS DISTINCT FROM EXCLUDED.evidence)
    OR (olp.alert_findings.status='resolved' AND olp.alert_findings.triaged_by IS NULL)`

const insertDueRemindersSQL = `WITH due AS (` + keyDueSQL + `)
 INSERT INTO olp.notification_deliveries(id,rule_id,api_key_id,due_at,reason,payload,status)
 SELECT uuidv7(),r.id,due.id,due.due_at,due.reason,
 jsonb_build_object('api_key_id',due.id,'api_key_name',due.name,'project_id',due.project_id,'due_at',due.due_at,'reason',due.reason,'auto_rotate',due.auto_rotate),'pending'
 FROM due JOIN olp.notification_rules r ON r.event=$1 AND r.subject_kind='api_key' AND r.subject_id=due.id AND r.project_id IS NOT DISTINCT FROM due.project_id
 JOIN olp.notification_destinations d ON d.id=r.destination_id
 WHERE r.enabled AND d.enabled AND due.due_at<=now()+make_interval(secs=>COALESCE((r.configuration->>'lead_time_seconds')::integer,86400))
 ON CONFLICT (rule_id,api_key_id,reason,due_at) WHERE api_key_id IS NOT NULL
 DO UPDATE SET status='pending',last_error_code=NULL,payload=excluded.payload
 WHERE olp.notification_deliveries.status='cancelled'`

const keyReminderCurrentSQL = `SELECT COALESCE(k.revoked_at IS NULL AND r.event=$2 AND r.subject_id=k.id AND r.project_id IS NOT DISTINCT FROM k.project_id AND CASE v.reason
 WHEN 'expiry' THEN k.expires_at=v.due_at
 ELSE ` + rotationActiveSQL + ` AND (` + rotationReminderDueSQL + `) AND ` + rotationDueSQL + `=v.due_at END,false)
 FROM olp.notification_deliveries v JOIN olp.api_keys k ON k.id=v.api_key_id JOIN olp.notification_rules r ON r.id=v.rule_id
 WHERE v.id=$1 FOR SHARE OF k,r`

func claimKeyReminders(ctx context.Context, tx pgx.Tx) (int, error) {
	if _, err := tx.Exec(ctx, cancelSupersededRemindersSQL, EventKeyExpiring); err != nil {
		return 0, err
	}
	resolved, err := tx.Exec(ctx, resolveSupersededKeyFindingsSQL, EventKeyExpiring)
	if err != nil {
		return 0, err
	}
	findings, err := tx.Exec(ctx, upsertDueKeyFindingsSQL, EventKeyExpiring)
	if err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, insertDueRemindersSQL, EventKeyExpiring)
	return int(resolved.RowsAffected() + findings.RowsAffected() + tag.RowsAffected()), err
}

func keyReminderCurrent(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var current bool
	err := tx.QueryRow(ctx, keyReminderCurrentSQL, id, EventKeyExpiring).Scan(&current)
	return current, err
}
