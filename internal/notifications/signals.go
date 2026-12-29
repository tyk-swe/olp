package notifications

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/providers/catalog"
)

const EvaluatedRuleLimit = 1000

type signalEnv struct {
	now         time.Time
	silenceNow  time.Time
	fleet       *fleet.State
	reference   *catalog.Signed
	log         *slog.Logger
	newID       func() string
	workerClock func() time.Time
}

type evaluator func(ctx context.Context, tx pgx.Tx, rule signalRule, env signalEnv) (int, error)

type signalReader func(ctx context.Context, tx pgx.Tx, rule signalRule, env signalEnv) ([]notificationSignal, error)

type signalSource struct {
	read            signalReader
	recoversMissing bool
	announce        announcePolicy
}

type announcePolicy struct {
	recoveryOnly  bool
	recoveryEvent Event
}

func (p announcePolicy) announces(change signalChange) bool {
	return change != quiet && (!p.recoveryOnly || change == recovered)
}

func (p announcePolicy) event(rule Event, change signalChange) Event {
	if change == recovered && p.recoveryEvent != "" {
		return p.recoveryEvent
	}
	return rule
}

type evaluatedRule struct {
	rule     signalRule
	evaluate evaluator
}

func (w *deliveryWorker) claimSignals(ctx context.Context, tx pgx.Tx) (int, error) {
	rules, err := readEvaluatedRules(ctx, tx)
	if err != nil || len(rules) == 0 {
		return 0, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, signalClockSQL).Scan(&now); err != nil {
		return 0, err
	}
	env := signalEnv{now: now, silenceNow: w.Now(), fleet: w.Fleet, reference: w.Catalog, log: w.Log, newID: w.NewID, workerClock: w.Now}
	claimed := 0
	for _, rule := range rules {
		count, err := rule.evaluate(ctx, tx, rule.rule, env)
		if err != nil {
			return 0, err
		}
		claimed += count
	}
	return claimed, nil
}

func readEvaluatedRules(ctx context.Context, tx pgx.Tx) ([]evaluatedRule, error) {
	rows, err := tx.Query(ctx, signalRulesSQL, evaluatedEvents, EvaluatedRuleLimit+1)
	if err != nil {
		return nil, err
	}
	rules, err := pgx.CollectRows(rows, scanEvaluatedRule)
	if err != nil {
		return nil, err
	}
	if len(rules) > EvaluatedRuleLimit {
		return nil, errSignalLimit
	}
	return rules, nil
}

func scanEvaluatedRule(row pgx.CollectableRow) (evaluatedRule, error) {
	var rule signalRule
	var raw json.RawMessage
	if err := row.Scan(&rule.id, &rule.event, &rule.name, &rule.project, &raw, &rule.createdAt, &rule.silence.startsAt, &rule.silence.endsAt, &rule.hasDestination); err != nil {
		return evaluatedRule{}, err
	}
	makeEvaluator := events[rule.event].evaluator
	if makeEvaluator == nil {
		return evaluatedRule{}, fmt.Errorf("notification event %q is not evaluated", rule.event)
	}
	evaluate, err := makeEvaluator(raw)
	if err != nil {
		return evaluatedRule{}, err
	}
	return evaluatedRule{rule: rule, evaluate: evaluate}, nil
}

func signals(source signalSource, cooldownSeconds int) evaluator {
	cooldown := time.Duration(cooldownSeconds) * time.Second
	return func(ctx context.Context, tx pgx.Tx, rule signalRule, env signalEnv) (int, error) {
		readings, err := source.read(ctx, tx, rule, env)
		if errors.Is(err, errSignalLimit) {
			env.log.Warn("notification rule exceeds signal scope", "rule", rule.id, "event", rule.event)
			return 0, nil
		}
		if errors.Is(err, errSignalUnavailable) {
			env.log.Warn("notification signal evaluation unavailable", "event", rule.event, "code", "signal_source")
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		seen := make(map[string]bool, len(readings))
		readSet := make(map[string]struct{}, len(readings))
		readSubjects := make([]string, 0, len(readings))
		for _, signal := range readings {
			seen[signal.subject] = true
			if signal.reading.kind == readingUnknown {
				continue
			}
			if _, ok := readSet[signal.subject]; !ok {
				readSet[signal.subject] = struct{}{}
				readSubjects = append(readSubjects, signal.subject)
			}
		}
		if len(readSubjects) == 0 && !source.recoversMissing {
			return 0, nil
		}
		slices.Sort(readSubjects)
		states, activeSubjects, err := lockSignalStates(ctx, tx, rule, source.recoversMissing, readSubjects, env)
		if err != nil {
			return 0, err
		}
		dirty := make(map[string]struct{})
		var deliveries []signalDelivery
		var findings []alertFindingUpsert
		var resolutions []alertFindingResolution
		apply := func(signal notificationSignal) error {
			if signal.reading.kind == readingUnknown {
				return nil
			}
			current := states[signal.subject]
			next, err := rule.transition(current, signal.reading, source.announce, env, cooldown)
			if err != nil {
				return err
			}
			states[signal.subject] = next.state
			if !signalStateEqual(next.state, current) || next.change != quiet {
				dirty[signal.subject] = struct{}{}
			}
			if next.change == triggered && !source.announce.recoveryOnly || next.change == recovered && source.announce.recoveryOnly {
				ev, err := marshalEvidence(signal.evidence)
				if err != nil {
					return err
				}
				findings = append(findings, alertFindingUpsert{
					id:          env.newID(),
					ruleID:      rule.id,
					event:       rule.event,
					projectID:   findingProjectID(rule.project, signal.evidence),
					subject:     signal.subject,
					incidentKey: signalIncidentKey(rule.id, signal.subject, next.state.incident),
					evidence:    ev,
					triggeredAt: env.now,
				})
			} else if next.change == recovered && !source.announce.recoveryOnly {
				ev, err := marshalEvidence(signal.evidence)
				if err != nil {
					return err
				}
				resolutions = append(resolutions, alertFindingResolution{
					ruleID:      rule.id,
					incidentKey: signalIncidentKey(rule.id, signal.subject, next.state.incident),
					evidence:    ev,
					resolvedAt:  env.now,
				})
			}
			if !rule.hasDestination || !source.announce.announces(next.change) {
				return nil
			}
			delivery, err := buildSignalDelivery(rule, source.announce, signal, next, env)
			if err != nil {
				return err
			}
			deliveries = append(deliveries, delivery)
			return nil
		}
		for _, signal := range readings {
			if err := apply(signal); err != nil {
				return 0, err
			}
		}
		for _, subject := range activeSubjects {
			if seen[subject] {
				continue
			}
			if err := apply(notificationSignal{
				subject: subject, reading: observedReading(false),
				evidence: recoveryEvidence{RecoveryReason: "subject_no_longer_in_scope"},
			}); err != nil {
				return 0, err
			}
		}
		if err := upsertSignalStates(ctx, tx, rule.id, states, dirty); err != nil {
			return 0, err
		}
		upserted, err := upsertAlertFindings(ctx, tx, findings)
		if err != nil {
			return 0, err
		}
		resolved, err := resolveAlertFindings(ctx, tx, resolutions)
		if err != nil {
			return 0, err
		}
		delivered, err := insertSignalDeliveries(ctx, tx, rule.id, deliveries)
		if err != nil {
			return 0, err
		}
		return max(delivered, upserted+resolved), nil
	}
}

func lockSignalStates(ctx context.Context, tx pgx.Tx, rule signalRule, recoversMissing bool, subjects []string, env signalEnv) (map[string]signalState, []string, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if recoversMissing {
		rows, err = tx.Query(ctx, lockSignalStatesWithActiveSQL, rule.id, subjects, signalScopeLimit+1)
	} else {
		rows, err = tx.Query(ctx, lockSignalStatesSQL, rule.id, subjects)
	}
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	states := make(map[string]signalState, len(subjects))
	var activeSubjects []string
	for rows.Next() {
		var subject string
		var state signalState
		if err := rows.Scan(&subject, &state.active, &state.incident, &state.lastTriggerAt, &state.triggerPending); err != nil {
			return nil, nil, err
		}
		states[subject] = state
		if recoversMissing && state.active {
			activeSubjects = append(activeSubjects, subject)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if recoversMissing && len(activeSubjects) > signalScopeLimit {
		env.log.Warn("notification rule exceeds recovery scope", "rule", rule.id, "event", rule.event)
		activeSubjects = nil
	}
	return states, activeSubjects, nil
}

func signalStateEqual(a, b signalState) bool {
	return a.active == b.active &&
		a.incident == b.incident &&
		a.triggerPending == b.triggerPending &&
		timePtrEqual(a.lastTriggerAt, b.lastTriggerAt)
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

type signalState struct {
	active         bool
	incident       int64
	lastTriggerAt  *time.Time
	triggerPending bool
}

type signalChange int

const (
	quiet signalChange = iota
	triggered
	recovered
)

type signalTransition struct {
	state  signalState
	change signalChange
}

func transitionSignal(current signalState, r reading, a announcePolicy, now time.Time, cooldown time.Duration) (signalTransition, error) {
	if a.recoveryOnly {
		cooldown = 0
	}
	switch r.kind {
	case readingObserved:
		return current.toward(r.active, now, cooldown)
	case readingMeasured:
		return current.toward(r.band.breached(r.value, current.active), now, cooldown)
	default:
		return signalTransition{state: current}, nil
	}
}

type silenceWindow struct {
	startsAt, endsAt *time.Time
}

func (w silenceWindow) active(now time.Time) bool {
	return w.startsAt != nil && w.endsAt != nil && !now.Before(*w.startsAt) && now.Before(*w.endsAt)
}

func (r signalRule) transition(current signalState, rdg reading, policy announcePolicy, env signalEnv, cooldown time.Duration) (signalTransition, error) {
	if r.event != EventRouteLatency {
		return transitionSignal(current, rdg, policy, env.now, cooldown)
	}
	muted := r.silence.active(env.silenceNow)
	if muted || current.triggerPending {
		cooldown = 0
	}
	next, err := transitionSignal(current, rdg, policy, env.now, cooldown)
	if err != nil {
		return signalTransition{}, err
	}
	switch {
	case next.change == triggered && muted:
		return signalTransition{state: signalState{
			active: true, incident: next.state.incident, lastTriggerAt: current.lastTriggerAt,
			triggerPending: current.triggerPending || !current.active,
		}}, nil
	case next.change == recovered && current.triggerPending:
		return signalTransition{state: next.state}, nil
	default:
		return next, nil
	}
}

func (s signalState) toward(breaching bool, now time.Time, cooldown time.Duration) (signalTransition, error) {
	switch {
	case !breaching && s.active:
		return signalTransition{state: signalState{incident: s.incident, lastTriggerAt: s.lastTriggerAt}, change: recovered}, nil
	case !breaching, s.lastTriggerAt != nil && now.Before(s.lastTriggerAt.Add(cooldown)):
		return signalTransition{state: s}, nil
	case !s.active && s.incident == math.MaxInt64:
		return signalTransition{}, errors.New("notification incident counter exhausted")
	default:
		return signalTransition{state: signalState{active: true, incident: s.breachIncident(), lastTriggerAt: &now}, change: triggered}, nil
	}
}

func (s signalState) breachIncident() int64 {
	if s.active {
		return s.incident
	}
	return s.incident + 1
}

type signalRule struct {
	id, name       string
	event          Event
	project        *string
	createdAt      time.Time
	silence        silenceWindow
	hasDestination bool
}

type notificationSignal struct {
	subject  string
	reading  reading
	evidence any
}

type readingKind uint8

const (
	readingUnknown readingKind = iota
	readingObserved
	readingMeasured
)

type reading struct {
	kind   readingKind
	active bool
	value  decimal.Decimal
	band   band
}

func observedReading(active bool) reading {
	return reading{kind: readingObserved, active: active}
}

func measuredReading(value decimal.Decimal, b band) reading {
	return reading{kind: readingMeasured, value: value, band: b}
}

type signalDelivery struct {
	id       string
	event    string
	dedupKey string
	resolved bool
	payload  []byte
}

func signalIncidentKey(ruleID, subject string, incident int64) string {
	digest := sha256.Sum256([]byte(ruleID + ":" + subject))
	return "olp:" + hex.EncodeToString(digest[:]) + ":" + strconv.FormatInt(incident, 10)
}

func buildSignalDelivery(rule signalRule, policy announcePolicy, signal notificationSignal, next signalTransition, env signalEnv) (signalDelivery, error) {
	incidentKey := signalIncidentKey(rule.id, signal.subject, next.state.incident)
	dedupKey := next.change.dedupKey(incidentKey, env.now)
	event := policy.event(rule.event, next.change)
	resolved := next.change == recovered
	id := env.newID()
	payload, err := json.Marshal(signalPayload{
		envelope: envelope{
			Version: 1, DeliveryID: id, Event: event, RuleID: rule.id, RuleName: rule.name,
			DedupKey: dedupKey, Resolved: resolved,
		},
		IncidentKey: incidentKey, Subject: signal.subject, Incident: next.state.incident,
		OccurredAt: env.now.UTC().Format(time.RFC3339Nano), Evidence: signal.evidence,
	})
	if err != nil {
		return signalDelivery{}, err
	}
	return signalDelivery{
		id: id, event: string(event), dedupKey: dedupKey, resolved: resolved, payload: payload,
	}, nil
}

func upsertSignalStates(ctx context.Context, tx pgx.Tx, ruleID string, states map[string]signalState, dirty map[string]struct{}) error {
	if len(dirty) == 0 {
		return nil
	}
	subjects := make([]string, 0, len(dirty))
	for subject := range dirty {
		subjects = append(subjects, subject)
	}
	slices.Sort(subjects)
	actives := make([]bool, len(subjects))
	incidents := make([]int64, len(subjects))
	lastTriggers := make([]*time.Time, len(subjects))
	triggerPendings := make([]bool, len(subjects))
	for i, subject := range subjects {
		state := states[subject]
		actives[i] = state.active
		incidents[i] = state.incident
		lastTriggers[i] = state.lastTriggerAt
		triggerPendings[i] = state.triggerPending
	}
	_, err := tx.Exec(ctx, upsertSignalStatesSQL, ruleID, subjects, actives, incidents, lastTriggers, triggerPendings)
	return err
}

func insertSignalDeliveries(ctx context.Context, tx pgx.Tx, ruleID string, deliveries []signalDelivery) (int, error) {
	if len(deliveries) == 0 {
		return 0, nil
	}
	ids := make([]string, len(deliveries))
	events := make([]string, len(deliveries))
	dedupKeys := make([]string, len(deliveries))
	resolveds := make([]bool, len(deliveries))
	payloads := make([][]byte, len(deliveries))
	for i, d := range deliveries {
		ids[i] = d.id
		events[i] = d.event
		dedupKeys[i] = d.dedupKey
		resolveds[i] = d.resolved
		payloads[i] = d.payload
	}
	tag, err := tx.Exec(ctx, insertSignalDeliveriesSQL, ruleID, ids, events, dedupKeys, resolveds, payloads)
	return int(tag.RowsAffected()), err
}

func (c signalChange) dedupKey(incidentKey string, now time.Time) string {
	if c == recovered {
		return incidentKey
	}
	return incidentKey + ":" + strconv.FormatInt(now.UnixNano(), 10)
}

type signalPayload struct {
	envelope
	IncidentKey string `json:"incident_key"`
	Subject     string `json:"subject,omitempty"`
	Incident    int64  `json:"incident"`
	OccurredAt  string `json:"occurred_at"`
	Evidence    any    `json:"evidence"`
}

const signalRulesSQL = `SELECT r.id::text,r.event,r.name,r.project_id::text,r.configuration,r.created_at,
 CASE WHEN d.type='webhook' THEN r.silence_starts_at END, CASE WHEN d.type='webhook' THEN r.silence_ends_at END,
 COALESCE(d.enabled,false)
 FROM olp.notification_rules r LEFT JOIN olp.notification_destinations d ON d.id=r.destination_id
 WHERE r.enabled AND r.event=ANY($1)
 ORDER BY r.id LIMIT $2`

const signalClockSQL = `SELECT now()`

const lockSignalStatesSQL = `SELECT subject,active,incident,last_trigger_at,trigger_pending
 FROM olp.notification_signal_states
 WHERE rule_id=$1 AND subject=ANY($2::text[])
 ORDER BY subject FOR UPDATE`

const lockSignalStatesWithActiveSQL = `WITH active_rows AS (
 SELECT subject FROM olp.notification_signal_states
 WHERE rule_id=$1 AND active ORDER BY subject LIMIT $3
),
target_subjects AS (
 SELECT subject FROM unnest($2::text[]) AS u(subject)
 UNION
 SELECT subject FROM active_rows
)
SELECT s.subject,s.active,s.incident,s.last_trigger_at,s.trigger_pending
 FROM olp.notification_signal_states s
 JOIN target_subjects t ON t.subject=s.subject
 WHERE s.rule_id=$1
 ORDER BY s.subject FOR UPDATE OF s`

const upsertSignalStatesSQL = `INSERT INTO olp.notification_signal_states(rule_id,subject,active,incident,last_trigger_at,trigger_pending,checked_at)
 SELECT $1,u.subject,u.active,u.incident,u.last_trigger_at,u.trigger_pending,now()
 FROM unnest($2::text[],$3::boolean[],$4::bigint[],$5::timestamptz[],$6::boolean[])
  AS u(subject,active,incident,last_trigger_at,trigger_pending)
 ON CONFLICT(rule_id,subject) DO UPDATE
 SET active=EXCLUDED.active,incident=EXCLUDED.incident,last_trigger_at=EXCLUDED.last_trigger_at,
  trigger_pending=EXCLUDED.trigger_pending,checked_at=now()`

const insertSignalDeliveriesSQL = `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status)
 SELECT u.id,$1,u.event,u.dedup_key,u.resolved,u.payload,'pending'
 FROM unnest($2::uuid[],$3::text[],$4::text[],$5::boolean[],$6::jsonb[])
  AS u(id,event,dedup_key,resolved,payload)
 ON CONFLICT DO NOTHING`

const insertSignalDeliverySQL = `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status)
 VALUES($1,$2,$3,$4,$5,$6,'pending') ON CONFLICT DO NOTHING`
