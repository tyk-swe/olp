package notifications

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/management/contract"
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

type delivery struct {
	id, ruleID, ruleName string
	event                contract.NotificationEvent
	attempts             int
	kind                 deliveryKind
}

type deliveryKind interface{ sealedDeliveryKind() }

type budgetAlert struct {
	subjectKind, subjectID, windowKind string
	windowID                           int64
	threshold                          int32
	accrued, limit, currency           string
}

type keyReminder struct{ payload []byte }

type signalIncident struct {
	payload      []byte
	key, subject string
	number       int64
	resolved     bool
}

type storedPayload struct {
	payload  []byte
	key      string
	resolved bool
}

func (budgetAlert) sealedDeliveryKind() {}

func (keyReminder) sealedDeliveryKind() {}

func (signalIncident) sealedDeliveryKind() {}

func (storedPayload) sealedDeliveryKind() {}

type pendingRow struct {
	id, ruleID, ruleName               string
	event                              contract.NotificationEvent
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

func (r pendingRow) kind() deliveryKind {
	switch {
	case r.windowID.Valid:
		return budgetAlert{
			subjectKind: r.subjectKind.String, subjectID: r.subjectID.String, windowKind: r.windowKind.String,
			windowID: r.windowID.Int64, threshold: r.threshold.Int32,
			accrued: r.accrued.String, limit: r.limit.String, currency: r.currency,
		}
	case r.reminder:
		return keyReminder{payload: r.payload}
	case r.incident.Valid && r.subject.String != "":
		return signalIncident{payload: r.payload, key: r.incidentKey.String, subject: r.subject.String, number: r.incident.Int64, resolved: r.resolved}
	}
	return storedPayload{payload: r.payload, key: r.incidentKey.String, resolved: r.resolved}
}

func (d delivery) lockKey() string {
	switch k := d.kind.(type) {
	case signalIncident:
		return k.key
	case storedPayload:
		return k.key
	}
	return ""
}

func (d delivery) message(now time.Time) (message, error) {
	switch k := d.kind.(type) {
	case budgetAlert:
		body, err := json.Marshal(budgetAlertBody{
			deliveryIdentity: d.identity(),
			SubjectKind:      k.subjectKind, SubjectID: k.subjectID, WindowKind: k.windowKind,
			WindowID: k.windowID, ThresholdPercent: k.threshold, Accrued: k.accrued,
			Limit: k.limit, Currency: k.currency,
		})
		if err != nil {
			return message{}, err
		}
		return newMessage(body, d.event, d.ruleName, d.ruleID+":"+string(d.event)+":"+strconv.FormatInt(k.windowID, 10), false, now)
	case keyReminder:
		return d.payloadMessage(k.payload, d.id, false, now)
	case signalIncident:
		return d.payloadMessage(k.payload, k.key, k.resolved, now)
	case storedPayload:
		return d.payloadMessage(k.payload, cmp.Or(k.key, d.id), k.resolved, now)
	}
	return message{}, errors.New("delivery has no kind")
}

type deliveryIdentity struct {
	Event      contract.NotificationEvent `json:"event"`
	RuleID     string                     `json:"rule_id"`
	RuleName   string                     `json:"rule_name"`
	DeliveryID string                     `json:"delivery_id"`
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

func (d delivery) payloadMessage(payload []byte, dedupKey string, resolved bool, now time.Time) (message, error) {
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(payload, &stored); err != nil {
		return message{}, err
	}
	identity, err := json.Marshal(d.identity())
	if err != nil {
		return message{}, err
	}
	overlay, err := decodeObject(identity)
	if err != nil {
		return message{}, err
	}
	body, err := json.Marshal(maps.Collect(func(yield func(string, json.RawMessage) bool) {
		for _, source := range []map[string]json.RawMessage{stored, overlay} {
			for key, value := range source {
				if !yield(key, value) {
					return
				}
			}
		}
	}))
	if err != nil {
		return message{}, err
	}
	return newMessage(body, d.event, d.ruleName, dedupKey, resolved, now)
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
		return delivery{id: r.id, ruleID: r.ruleID, ruleName: r.ruleName, event: r.event, attempts: r.attempts, kind: r.kind()}, err
	})
}

type deliveryDB interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func (w *deliveryWorker) deliver(ctx context.Context, d delivery) bool {
	key := d.lockKey()
	if key == "" {
		return w.attempt(ctx, w.Pool, d)
	}
	conn, locked := w.lockIncident(ctx, d.id, key)
	if !locked {
		return false
	}
	defer w.unlockIncident(ctx, conn, d.id, key)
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
	_ = conn.Hijack().Close(closing)
}

func (d delivery) current(ctx context.Context, tx pgx.Tx) (bool, error) {
	switch k := d.kind.(type) {
	case keyReminder:
		return keyReminderCurrent(ctx, tx, d.id)
	case signalIncident:
		if k.resolved {
			return true, nil
		}
		var current bool
		err := tx.QueryRow(ctx, signalDeliveryCurrentSQL, d.ruleID, k.subject, k.number).Scan(&current)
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

func attemptOutcome(code Failure) (contract.NotificationDeliveryStatus, *Failure) {
	if code == "" {
		return contract.NotificationDeliveryStatusDelivered, nil
	}
	return contract.NotificationDeliveryStatusFailed, &code
}

func (w *deliveryWorker) send(ctx context.Context, d delivery, target destination, secret []byte) Failure {
	m, err := d.message(w.Now())
	if err != nil {
		return invalidDestinationCode
	}
	code := sendErrorCode(w.Sender.send(ctx, target, secret, m))
	if ctx.Err() != nil && (code == networkCode || code == timeoutCode) {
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

func (w *deliveryWorker) notificationDestination(ctx context.Context, tx pgx.Tx, ruleID string) (destination, []byte, error) {
	var d destination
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
