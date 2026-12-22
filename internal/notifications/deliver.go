package notifications

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	cancelSupersededSQL = `UPDATE olp.notification_deliveries SET status='cancelled',last_error_code='superseded' WHERE id=$1`
	claimAttemptSQL     = `UPDATE olp.notification_deliveries SET attempts=attempts+1,last_attempt_at=now(),
 status=CASE WHEN attempts+1=$3 THEN 'failed' ELSE status END,
 last_error_code=CASE WHEN attempts+1=$3 THEN $4 ELSE last_error_code END
 WHERE id=$1 AND attempts=$2 AND attempts<$3 AND status IN ('pending','failed')`
	recordAttemptSQL = `UPDATE olp.notification_deliveries
 SET status=$2,last_error_code=$3,delivered_at=CASE WHEN $4 THEN now() ELSE delivered_at END WHERE id=$1 AND attempts=$5`
	connectionCloseTimeout = 5 * time.Second
)

type deliveryKind uint8

const (
	deliveryStoredPayload deliveryKind = iota
	deliveryBudgetAlert
	deliveryKeyReminder
	deliverySignalIncident
)

type delivery struct {
	id, ruleID, ruleName string
	event                Event
	attempts             int
	kind                 deliveryKind
	budget               budgetAlertBody
	payload              []byte
	incidentKey          string
	subject              string
	incident             int64
	resolved             bool
}

type pendingRow struct {
	id, ruleID, ruleName               string
	event                              Event
	attempts                           int
	subjectKind, subjectID, windowKind pgtype.Text
	windowID                           pgtype.Int8
	threshold                          pgtype.Int4
	accrued, limit                     pgtype.Text
	currency                           string
	payload                            []byte
	reminder                           bool
	incidentKey, subject               pgtype.Text
	incident                           pgtype.Int8
	resolved                           bool
}

func (r pendingRow) delivery() delivery {
	d := delivery{id: r.id, ruleID: r.ruleID, ruleName: r.ruleName, event: r.event, attempts: r.attempts}
	switch {
	case r.windowID.Valid:
		d.kind = deliveryBudgetAlert
		d.budget = budgetAlertBody{
			SubjectKind:      r.subjectKind.String,
			SubjectID:        r.subjectID.String,
			WindowKind:       r.windowKind.String,
			WindowID:         r.windowID.Int64,
			ThresholdPercent: r.threshold.Int32,
			Accrued:          r.accrued.String,
			Limit:            r.limit.String,
			Currency:         r.currency,
		}
	case r.reminder:
		d.kind = deliveryKeyReminder
		d.payload = r.payload
	case r.incident.Valid && r.subject.String != "":
		d.kind = deliverySignalIncident
		d.payload = r.payload
		d.incidentKey = r.incidentKey.String
		d.subject = r.subject.String
		d.incident = r.incident.Int64
		d.resolved = r.resolved
	default:
		d.kind = deliveryStoredPayload
		d.payload = r.payload
		d.incidentKey = r.incidentKey.String
		d.resolved = r.resolved
	}
	return d
}

func (d delivery) message(now time.Time) (message, error) {
	switch d.kind {
	case deliveryBudgetAlert:
		alert := d.budget
		alert.deliveryIdentity = d.identity()
		body, err := json.Marshal(alert)
		if err != nil {
			return message{}, err
		}
		return newMessage(body, d.event, d.ruleName, d.ruleID+":"+string(d.event)+":"+strconv.FormatInt(d.budget.WindowID, 10), false, now)
	case deliveryKeyReminder:
		return d.payloadMessage(d.id, now)
	case deliverySignalIncident:
		return d.payloadMessage(d.incidentKey, now)
	case deliveryStoredPayload:
		return d.payloadMessage(cmp.Or(d.incidentKey, d.id), now)
	}
	return message{}, errors.New("delivery has no kind")
}

type deliveryIdentity struct {
	Event      Event  `json:"event"`
	RuleID     string `json:"rule_id"`
	RuleName   string `json:"rule_name"`
	DeliveryID string `json:"delivery_id"`
}

type budgetAlertBody struct {
	deliveryIdentity
	SubjectKind      string `json:"subject_kind"`
	SubjectID        string `json:"subject_id"`
	WindowKind       string `json:"window_kind"`
	WindowID         int64  `json:"window_id"`
	ThresholdPercent int32  `json:"threshold_percent"`
	Accrued          string `json:"accrued"`
	Limit            string `json:"limit"`
	Currency         string `json:"currency"`
}

func (d delivery) identity() deliveryIdentity {
	return deliveryIdentity{Event: d.event, RuleID: d.ruleID, RuleName: d.ruleName, DeliveryID: d.id}
}

func mustMarshalString(value string) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func (d delivery) payloadMessage(dedupKey string, now time.Time) (message, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(d.payload, &fields); err != nil {
		return message{}, err
	}
	if fields == nil {
		fields = make(map[string]json.RawMessage, 4)
	}
	fields["event"] = mustMarshalString(string(d.event))
	fields["rule_id"] = mustMarshalString(d.ruleID)
	fields["rule_name"] = mustMarshalString(d.ruleName)
	fields["delivery_id"] = mustMarshalString(d.id)
	body, err := json.Marshal(fields)
	if err != nil {
		return message{}, err
	}
	return newMessageFromFields(body, fields, d.event, d.ruleName, dedupKey, d.resolved, now), nil
}

func (w *deliveryWorker) pending(ctx context.Context) ([]delivery, error) {
	rows, err := w.Pool.Query(ctx, pendingChannelDeliverySQL, maxDeliveryAttempts, deliveriesPerPass)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (delivery, error) {
		var r pendingRow
		err := row.Scan(&r.id, &r.ruleID, &r.event, &r.attempts, &r.ruleName,
			&r.subjectKind, &r.subjectID, &r.windowKind, &r.windowID, &r.threshold, &r.accrued, &r.limit, &r.currency,
			&r.payload, &r.reminder, &r.incidentKey, &r.subject, &r.incident, &r.resolved)
		return r.delivery(), err
	})
}

type deliveryDB interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func (w *deliveryWorker) deliver(ctx context.Context, d delivery) bool {
	if d.incidentKey == "" {
		return w.attempt(ctx, w.Pool, d)
	}
	conn, locked := w.lockIncident(ctx, d.id, d.incidentKey)
	if !locked {
		return false
	}
	defer w.unlockIncident(ctx, conn, d.id, d.incidentKey)
	return w.attempt(ctx, conn, d)
}

func (w *deliveryWorker) lockIncident(ctx context.Context, id, key string) (*pgxpool.Conn, bool) {
	conn, err := w.Pool.Acquire(ctx)
	if err != nil {
		w.Log.Warn("notification incident connection failed", "delivery", id, "error", err)
		return nil, false
	}
	var locked bool
	if err := conn.QueryRow(ctx, tryIncidentLockSQL, key, incidentLockSeed).Scan(&locked); err != nil {
		w.Log.Warn("notification incident lock failed", "delivery", id, "error", err)
		discard(ctx, conn)
		return nil, false
	}
	if !locked {
		conn.Release()
		return nil, false
	}
	return conn, true
}

func (w *deliveryWorker) unlockIncident(ctx context.Context, conn *pgxpool.Conn, id, key string) {
	unlock, done := context.WithTimeout(context.WithoutCancel(ctx), connectionCloseTimeout)
	defer done()
	if _, err := conn.Exec(unlock, unlockIncidentSQL, key, incidentLockSeed); err != nil {
		w.Log.Warn("notification incident unlock failed", "delivery", id, "error", err)
		discard(ctx, conn)
		return
	}
	conn.Release()
}

func discard(ctx context.Context, conn *pgxpool.Conn) {
	closing, done := context.WithTimeout(context.WithoutCancel(ctx), connectionCloseTimeout)
	defer done()
	database.Detach(conn, database.NotificationDiscard).Close(closing)
}

func (d delivery) current(ctx context.Context, tx pgx.Tx) (bool, error) {
	switch d.kind {
	case deliveryKeyReminder:
		return keyReminderCurrent(ctx, tx, d.id)
	case deliverySignalIncident:
		if d.resolved {
			return true, nil
		}
		var current bool
		err := tx.QueryRow(ctx, signalDeliveryCurrentSQL, d.ruleID, d.subject, d.incident).Scan(&current)
		return current, err
	}
	return true, nil
}

func (w *deliveryWorker) attempt(ctx context.Context, db deliveryDB, d delivery) bool {
	tx, err := db.Begin(ctx)
	if err != nil {
		w.Log.Warn("notification delivery claim failed", "delivery", d.id, "error", err)
		return false
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := d.current(ctx, tx)
	if err != nil {
		w.Log.Warn("notification delivery check failed", "delivery", d.id, "error", err)
		return false
	}
	if !current {
		if err := cancelSuperseded(ctx, tx, d.id); err != nil {
			w.Log.Warn("notification cancellation failed", "delivery", d.id, "error", err)
		}
		return false
	}
	claimed, err := tx.Exec(ctx, claimAttemptSQL, d.id, d.attempts, maxDeliveryAttempts, outcomeUnknownCode)
	if err != nil {
		w.Log.Warn("notification delivery claim failed", "delivery", d.id, "error", err)
		return false
	}
	if claimed.RowsAffected() == 0 {
		return false
	}
	target, secret, err := w.notificationDestination(ctx, tx, d.ruleID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		w.Log.Warn("notification destination unavailable", "delivery", d.id, "error", err)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		w.Log.Warn("notification delivery claim failed", "delivery", d.id, "error", err)
		return false
	}
	code := w.send(ctx, d, target, secret)
	status, lastError := attemptOutcome(code)
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCloseTimeout)
	defer cancel()
	if _, err := db.Exec(recording, recordAttemptSQL, d.id, status, lastError, code == "", d.attempts+1); err != nil {
		w.Log.Warn("notification delivery update failed", "delivery", d.id, "error", err)
	}
	return true
}

func attemptOutcome(code Failure) (deliveryStatus, *Failure) {
	if code == "" {
		return deliveryStatusDelivered, nil
	}
	return deliveryStatusFailed, &code
}

func (w *deliveryWorker) send(ctx context.Context, d delivery, target Destination, secret []byte) Failure {
	m, err := d.message(w.Now())
	if err != nil {
		return invalidDestinationCode
	}
	code := sendErrorCode(w.Sender.send(ctx, target, secret, m))
	if ctx.Err() != nil && (code == NetworkCode || code == TimeoutCode) {
		return outcomeUnknownCode
	}
	return code
}

func cancelSuperseded(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, cancelSupersededSQL, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (w *deliveryWorker) notificationDestination(ctx context.Context, tx pgx.Tx, ruleID string) (Destination, []byte, error) {
	var d Destination
	var secretID *string
	if err := tx.QueryRow(ctx, readChannelDestinationSQL, ruleID).Scan(&d.URL, &secretID, &d.Type, &d.Configuration); err != nil {
		return d, nil, err
	}
	if secretID == nil {
		return d, nil, nil
	}
	secret, err := w.Keys.Read(ctx, tx, w.Installation, *secretID, secrets.NotificationSecret)
	return d, secret, err
}

const pendingChannelDeliverySQL = `SELECT v.id::text,v.rule_id::text,COALESCE(v.event,r.event),v.attempts,
 r.name,v.budget_subject_kind,v.budget_subject_id::text,v.budget_window_kind,v.window_id,v.threshold_percent,
 v.accrued::text,v.limit_amount::text,COALESCE(v.currency::text,''),v.payload,v.api_key_id IS NOT NULL,
 k.incident_key,v.payload->>'subject',CASE WHEN jsonb_typeof(v.payload->'incident')='number' THEN (v.payload->'incident')::bigint END,v.resolved
 FROM olp.notification_deliveries v JOIN olp.notification_rules r ON r.id=v.rule_id
 JOIN olp.notification_destinations d ON d.id=r.destination_id
 CROSS JOIN LATERAL (SELECT COALESCE(NULLIF(v.payload->>'incident_key',''),v.dedup_key) AS incident_key) k
 WHERE v.status IN ('pending','failed') AND v.attempts<$1 AND r.enabled AND d.enabled
 AND (v.last_attempt_at IS NULL OR v.attempts<1 OR v.last_attempt_at+make_interval(mins=>1<<GREATEST(v.attempts-1,0))<=now())
 AND (k.incident_key IS NULL OR NOT EXISTS(
 SELECT 1 FROM olp.notification_deliveries earlier JOIN olp.notification_rules er ON er.id=earlier.rule_id
 WHERE er.destination_id=r.destination_id AND er.enabled AND earlier.status IN ('pending','failed') AND earlier.attempts<$1
 AND COALESCE(NULLIF(earlier.payload->>'incident_key',''),earlier.dedup_key)=k.incident_key
 AND (earlier.created_at,earlier.id)<(v.created_at,v.id)))
 ORDER BY v.created_at,v.id LIMIT $2`

const readChannelDestinationSQL = `SELECT d.url,d.secret_id::text,d.type,d.configuration FROM olp.notification_rules r
 JOIN olp.notification_destinations d ON d.id=r.destination_id WHERE r.id=$1 AND r.enabled AND d.enabled FOR SHARE OF r,d`

const signalDeliveryCurrentSQL = `SELECT EXISTS(SELECT 1 FROM olp.notification_signal_states
 WHERE rule_id=$1 AND subject=$2 AND active AND incident=$3)`
