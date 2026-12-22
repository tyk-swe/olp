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
	if err := row.Scan(&rule.id, &rule.event, &rule.name, &rule.project, &raw, &rule.createdAt, &rule.silence.startsAt, &rule.silence.endsAt); err != nil {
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
		previous, err := previousSignalSubjects(ctx, tx, rule, source, env)
		if err != nil {
			return 0, err
		}
		seen := make(map[string]bool, len(readings))
		claimed := 0
		for _, signal := range readings {
			seen[signal.subject] = true
			count, err := claimSignal(ctx, tx, rule, source, cooldown, signal, env)
			if err != nil {
				return 0, err
			}
			claimed += count
		}
		recovered, err := recoverMissingSignals(ctx, tx, rule, source, cooldown, previous, seen, env)
		return claimed + recovered, err
	}
}

func previousSignalSubjects(ctx context.Context, tx pgx.Tx, rule signalRule, source signalSource, env signalEnv) ([]string, error) {
	if !source.recoversMissing {
		return nil, nil
	}
	subjects, err := activeSignalSubjects(ctx, tx, rule.id)
	if errors.Is(err, errSignalLimit) {
		env.log.Warn("notification rule exceeds recovery scope", "rule", rule.id, "event", rule.event)
		return nil, nil
	}
	return subjects, err
}

func recoverMissingSignals(ctx context.Context, tx pgx.Tx, rule signalRule, source signalSource, cooldown time.Duration, subjects []string, seen map[string]bool, env signalEnv) (int, error) {
	claimed := 0
	for _, subject := range subjects {
		if seen[subject] {
			continue
		}
		count, err := claimSignal(ctx, tx, rule, source, cooldown, notificationSignal{
			subject: subject, reading: observedReading(false),
			evidence: recoveryEvidence{RecoveryReason: "subject_no_longer_in_scope"},
		}, env)
		if err != nil {
			return 0, err
		}
		claimed += count
	}
	return claimed, nil
}

func activeSignalSubjects(ctx context.Context, tx pgx.Tx, ruleID string) ([]string, error) {
	rows, err := tx.Query(ctx, activeSignalStatesSQL, ruleID, signalScopeLimit+1)
	if err != nil {
		return nil, err
	}
	subjects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(subjects) > signalScopeLimit {
		return nil, errSignalLimit
	}
	return subjects, nil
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
	id, name  string
	event     Event
	project   *string
	createdAt time.Time
	silence   silenceWindow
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

func claimSignal(ctx context.Context, tx pgx.Tx, rule signalRule, source signalSource, cooldown time.Duration, signal notificationSignal, env signalEnv) (int, error) {
	if signal.reading.kind == readingUnknown {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, createSignalStateSQL, rule.id, signal.subject); err != nil {
		return 0, err
	}
	var current signalState
	if err := tx.QueryRow(ctx, lockSignalStateSQL, rule.id, signal.subject).Scan(&current.active, &current.incident, &current.lastTriggerAt, &current.triggerPending); err != nil {
		return 0, err
	}
	next, err := rule.transition(current, signal.reading, source.announce, env, cooldown)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, updateSignalStateSQL, rule.id, signal.subject, next.state.active, next.state.incident, next.state.lastTriggerAt, next.state.triggerPending); err != nil {
		return 0, err
	}
	if !source.announce.announces(next.change) {
		return 0, nil
	}
	digest := sha256.Sum256([]byte(rule.id + ":" + signal.subject))
	incidentKey := "olp:" + hex.EncodeToString(digest[:]) + ":" + strconv.FormatInt(next.state.incident, 10)
	dedupKey := next.change.dedupKey(incidentKey, env.now)
	event := source.announce.event(rule.event, next.change)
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
		return 0, err
	}
	tag, err := tx.Exec(ctx, insertSignalDeliverySQL, id, rule.id, event, dedupKey, resolved, payload)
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
 CASE WHEN d.type='webhook' THEN r.silence_starts_at END, CASE WHEN d.type='webhook' THEN r.silence_ends_at END
 FROM olp.notification_rules r JOIN olp.notification_destinations d ON d.id=r.destination_id
 WHERE r.enabled AND d.enabled AND r.event=ANY($1)
 ORDER BY r.id LIMIT $2`

const signalClockSQL = `SELECT now()`

const createSignalStateSQL = `INSERT INTO olp.notification_signal_states(rule_id,subject) VALUES($1,$2) ON CONFLICT DO NOTHING`

const lockSignalStateSQL = `SELECT active,incident,last_trigger_at,trigger_pending FROM olp.notification_signal_states WHERE rule_id=$1 AND subject=$2 FOR UPDATE`

const updateSignalStateSQL = `UPDATE olp.notification_signal_states SET active=$3,incident=$4,last_trigger_at=$5,trigger_pending=$6,checked_at=now() WHERE rule_id=$1 AND subject=$2`

const insertSignalDeliverySQL = `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status)
 VALUES($1,$2,$3,$4,$5,$6,'pending') ON CONFLICT DO NOTHING`

const activeSignalStatesSQL = `SELECT subject FROM olp.notification_signal_states WHERE rule_id=$1 AND active ORDER BY subject LIMIT $2 FOR UPDATE`
