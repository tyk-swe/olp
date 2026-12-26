package notifications

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	cancelSupersededSQL = `UPDATE olp.notification_deliveries SET status='cancelled',last_error_code='superseded',lease_until=NULL
 WHERE id=$1 AND status IN ('pending','failed') AND (lease_until IS NULL OR lease_until<=now())`
	claimIncidentLeaseSQL = `INSERT INTO olp.notification_incident_leases(incident_key,delivery_id,leased_until)
 VALUES($1,$2,now()+make_interval(secs=>$3))
 ON CONFLICT (incident_key) DO UPDATE
 SET delivery_id=excluded.delivery_id,leased_until=excluded.leased_until
 WHERE olp.notification_incident_leases.leased_until<=now()`
	claimAttemptSQL = `UPDATE olp.notification_deliveries SET attempts=attempts+1,last_attempt_at=now(),
 lease_until=now()+make_interval(secs=>$5),
 status=CASE WHEN attempts+1=$3 THEN 'failed' ELSE status END,
 last_error_code=CASE WHEN attempts+1=$3 THEN $4 ELSE last_error_code END
 WHERE id=$1 AND attempts=$2 AND attempts<$3 AND status IN ('pending','failed')
 AND (lease_until IS NULL OR lease_until<=now())
 AND EXISTS(SELECT 1 FROM olp.notification_rules r JOIN olp.notification_destinations d ON d.id=r.destination_id
 WHERE r.id=olp.notification_deliveries.rule_id AND r.enabled AND d.enabled
 AND r.etag=$6 AND d.etag=$7 FOR SHARE OF r,d)`
	recordAttemptSQL = `UPDATE olp.notification_deliveries
 SET status=$2,last_error_code=$3,delivered_at=CASE WHEN $4 THEN now() ELSE delivered_at END,lease_until=NULL
 WHERE id=$1 AND attempts=$5`
	recordAttemptWithLeaseSQL = `WITH recorded AS (
 UPDATE olp.notification_deliveries
 SET status=$2,last_error_code=$3,delivered_at=CASE WHEN $4 THEN now() ELSE delivered_at END,lease_until=NULL
 WHERE id=$1 AND attempts=$5 RETURNING id
)
DELETE FROM olp.notification_incident_leases WHERE incident_key=$6 AND delivery_id IN (SELECT id FROM recorded)`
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

type prefetchedDestination struct {
	ruleETag, destinationETag string
	destination               Destination
	secret                    []byte
}

func (w *deliveryWorker) prefetchDestinations(ctx context.Context, deliveries []delivery) (map[string]prefetchedDestination, error) {
	ruleIDs := make([]string, 0, len(deliveries))
	seenRules := make(map[string]struct{}, len(deliveries))
	for _, d := range deliveries {
		if _, ok := seenRules[d.ruleID]; ok {
			continue
		}
		seenRules[d.ruleID] = struct{}{}
		ruleIDs = append(ruleIDs, d.ruleID)
	}
	if len(ruleIDs) == 0 {
		return map[string]prefetchedDestination{}, nil
	}
	rows, err := w.Pool.Query(ctx, readChannelDestinationsSQL, ruleIDs)
	if err != nil {
		return nil, err
	}
	type destinationRow struct {
		ruleID   string
		target   prefetchedDestination
		secretID *string
	}
	fetched, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (destinationRow, error) {
		var r destinationRow
		err := row.Scan(&r.ruleID, &r.target.destination.URL, &r.secretID, &r.target.destination.Type, &r.target.destination.Configuration, &r.target.ruleETag, &r.target.destinationETag)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	var secretIDs []string
	for _, r := range fetched {
		if r.secretID != nil && *r.secretID != "" {
			secretIDs = append(secretIDs, *r.secretID)
		}
	}
	var secretsByID map[string][]byte
	if len(secretIDs) > 0 {
		if w.Keys == nil {
			w.Log.Warn("notification secret store unavailable")
		} else {
			secretsByID, err = w.Keys.ReadBatch(ctx, w.Pool, w.Installation, secretIDs, secrets.NotificationSecret)
			if err != nil {
				return nil, err
			}
		}
	}
	targets := make(map[string]prefetchedDestination, len(fetched))
	for _, r := range fetched {
		if r.secretID != nil && *r.secretID != "" {
			secret, ok := secretsByID[*r.secretID]
			if !ok {
				w.Log.Warn("notification destination unavailable", "rule", r.ruleID)
				continue
			}
			r.target.secret = secret
		}
		targets[r.ruleID] = r.target
	}
	return targets, nil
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

func (w *deliveryWorker) attempt(ctx context.Context, d delivery, targets map[string]prefetchedDestination) bool {
	target, ok := targets[d.ruleID]
	if !ok {
		return false
	}
	tx, err := w.Pool.Begin(ctx)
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
	leaseSecs := w.leaseDuration().Seconds()
	if d.incidentKey != "" {
		leased, err := tx.Exec(ctx, claimIncidentLeaseSQL, d.incidentKey, d.id, leaseSecs)
		if err != nil {
			w.Log.Warn("notification incident lease failed", "delivery", d.id, "error", err)
			return false
		}
		if leased.RowsAffected() == 0 {
			return false
		}
	}
	// Leave the delivery pending for a fresh prefetch if an administrator
	// changed the rule or destination while the worker waited for its turn.
	claimed, err := tx.Exec(ctx, claimAttemptSQL, d.id, d.attempts, maxDeliveryAttempts, outcomeUnknownCode, leaseSecs, target.ruleETag, target.destinationETag)
	if err != nil {
		w.Log.Warn("notification delivery claim failed", "delivery", d.id, "error", err)
		return false
	}
	if claimed.RowsAffected() == 0 {
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		w.Log.Warn("notification delivery claim failed", "delivery", d.id, "error", err)
		return false
	}
	code := w.send(ctx, d, target.destination, target.secret)
	status, lastError := attemptOutcome(code)
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCloseTimeout)
	defer cancel()
	if d.incidentKey == "" {
		_, err = w.Pool.Exec(recording, recordAttemptSQL, d.id, status, lastError, code == "", d.attempts+1)
	} else {
		_, err = w.Pool.Exec(recording, recordAttemptWithLeaseSQL, d.id, status, lastError, code == "", d.attempts+1, d.incidentKey)
	}
	if err != nil {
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

const pendingChannelDeliverySQL = `SELECT v.id::text,v.rule_id::text,COALESCE(v.event,r.event),v.attempts,
 r.name,v.budget_subject_kind,v.budget_subject_id::text,v.budget_window_kind,v.window_id,v.threshold_percent,
 v.accrued::text,v.limit_amount::text,COALESCE(v.currency::text,''),v.payload,v.api_key_id IS NOT NULL,
 k.incident_key,v.payload->>'subject',CASE WHEN jsonb_typeof(v.payload->'incident')='number' THEN (v.payload->'incident')::bigint END,v.resolved
 FROM olp.notification_deliveries v JOIN olp.notification_rules r ON r.id=v.rule_id
 JOIN olp.notification_destinations d ON d.id=r.destination_id
 CROSS JOIN LATERAL (SELECT COALESCE(NULLIF(v.payload->>'incident_key',''),v.dedup_key) AS incident_key) k
 WHERE v.status IN ('pending','failed') AND v.attempts<$1 AND r.enabled AND d.enabled
 AND (v.lease_until IS NULL OR v.lease_until<=now())
 AND (k.incident_key IS NULL OR NOT EXISTS(
 SELECT 1 FROM olp.notification_incident_leases l
 WHERE l.incident_key=k.incident_key AND l.leased_until>now()))
 AND (v.last_attempt_at IS NULL OR v.attempts<1 OR v.last_attempt_at+make_interval(mins=>1<<GREATEST(v.attempts-1,0))<=now())
 AND (k.incident_key IS NULL OR NOT EXISTS(
 SELECT 1 FROM olp.notification_deliveries earlier JOIN olp.notification_rules er ON er.id=earlier.rule_id
 WHERE er.destination_id=r.destination_id AND er.enabled
 AND ((earlier.status IN ('pending','failed') AND earlier.attempts<$1) OR earlier.lease_until>now())
 AND COALESCE(NULLIF(earlier.payload->>'incident_key',''),earlier.dedup_key)=k.incident_key
 AND (earlier.created_at,earlier.id)<(v.created_at,v.id)))
 ORDER BY v.created_at,v.id LIMIT $2`

const readChannelDestinationsSQL = `SELECT r.id::text,d.url,d.secret_id::text,d.type,d.configuration,r.etag::text,d.etag::text
 FROM olp.notification_rules r
 JOIN olp.notification_destinations d ON d.id=r.destination_id
 WHERE r.id=ANY($1::uuid[]) AND r.enabled AND d.enabled`

const signalDeliveryCurrentSQL = `SELECT EXISTS(SELECT 1 FROM olp.notification_signal_states
 WHERE rule_id=$1 AND subject=$2 AND active AND incident=$3)`
