package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type signalStep struct {
	at                         time.Duration
	value                      string
	active, trigger, recovered bool
	incident                   int64
}

func TestMeasuredSignalHysteresisAndCooldown(t *testing.T) {
	t.Parallel()
	latency := func(raw json.RawMessage) (measuredConfig, error) {
		configuration, err := resolveLatency(raw)
		return configuration.measuredConfig, err
	}
	for _, test := range []struct {
		event   Event
		resolve func(json.RawMessage) (measuredConfig, error)
		steps   []signalStep
	}{
		{EventProviderErrorRate, errorRateDefaults.resolve, []signalStep{
			{at: 0, value: "0.09"},
			{at: time.Minute, value: "0.1", active: true, trigger: true, incident: 1},
			{at: 2 * time.Minute, value: "0.06", active: true, incident: 1},
			{at: 3 * time.Minute, value: "0.4", active: true, incident: 1},
			{at: 16 * time.Minute, value: "0.4", active: true, trigger: true, incident: 1},
			{at: 17 * time.Minute, value: "0.05", recovered: true, incident: 1},
			{at: 18 * time.Minute, value: "0.07", incident: 1},
			{at: 40 * time.Minute, value: "0.2", active: true, trigger: true, incident: 2},
		}},
		{EventProviderCredentialFailing, credentialDefaults.resolve, []signalStep{
			{at: 0, value: "2"},
			{at: time.Minute, value: "3", active: true, trigger: true, incident: 1},
			{at: 2 * time.Minute, value: "1", active: true, incident: 1},
			{at: 3 * time.Minute, value: "0", recovered: true, incident: 1},
			{at: 4 * time.Minute, value: "3", incident: 1},
			{at: 5 * time.Minute, value: "0", incident: 1},
			{at: 6 * time.Minute, value: "2", incident: 1},
			{at: 16 * time.Minute, value: "3", active: true, trigger: true, incident: 2},
			{at: 17 * time.Minute, value: "0", recovered: true, incident: 2},
		}},
		{EventRouteLatency, latency, []signalStep{
			{at: 0, value: "999.9"},
			{at: time.Minute, value: "1000", active: true, trigger: true, incident: 1},
			{at: 2 * time.Minute, value: "800.1", active: true, incident: 1},
			{at: 3 * time.Minute, value: "800", recovered: true, incident: 1},
			{at: 4 * time.Minute, value: "900", incident: 1},
		}},
	} {
		t.Run(string(test.event), func(t *testing.T) {
			t.Parallel()
			configuration := resolved(t, test.resolve)
			cooldown := time.Duration(configuration.CooldownSeconds) * time.Second
			start := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
			state := signalState{}
			for _, step := range test.steps {
				r, err := configuration.measure(int64(configuration.MinimumSamples), &step.value)
				if err != nil {
					t.Fatal(err)
				}
				next, err := transitionSignal(state, r, announcePolicy{}, start.Add(step.at), cooldown)
				if err != nil {
					t.Fatal(err)
				}
				if next.state.active != step.active || (next.change == triggered) != step.trigger || (next.change == recovered) != step.recovered || next.state.incident != step.incident {
					t.Fatalf("at %s value %s: got %+v, want %+v", step.at, step.value, next, step)
				}
				state = next.state
			}
		})
	}
}

type fakeSignalRow struct {
	subject string
	state   signalState
}

type fakeSignalRows struct {
	pgx.Rows
	rows []fakeSignalRow
	idx  int
}

func (r *fakeSignalRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeSignalRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*(dest[0].(*string)) = row.subject
	*(dest[1].(*bool)) = row.state.active
	*(dest[2].(*int64)) = row.state.incident
	*(dest[3].(**time.Time)) = row.state.lastTriggerAt
	*(dest[4].(*bool)) = row.state.triggerPending
	return nil
}

func (r *fakeSignalRows) Close()     {}
func (r *fakeSignalRows) Err() error { return nil }

type recordedDelivery struct {
	id       string
	ruleID   string
	event    string
	dedupKey string
	resolved bool
	payload  []byte
}

type fakeSignalTx struct {
	pgx.Tx
	states           map[string]signalState
	deliveries       []recordedDelivery
	dedupSeen        map[string]bool
	findingsUpserted int
	findingsResolved int

	stateReads     int
	stateWrites    int
	deliveryWrites int
	lastUpserted   []string
}

func newFakeSignalTx(initial map[string]signalState) *fakeSignalTx {
	states := make(map[string]signalState, len(initial))
	maps.Copy(states, initial)
	return &fakeSignalTx{
		states:    states,
		dedupSeen: make(map[string]bool),
	}
}

func (f *fakeSignalTx) totalQueries() int {
	return f.stateReads + f.stateWrites + f.deliveryWrites
}

func (f *fakeSignalTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch sql {
	case lockSignalStatesSQL:
		f.stateReads++
		subjects := args[1].([]string)
		wanted := make(map[string]bool, len(subjects))
		for _, s := range subjects {
			wanted[s] = true
		}
		var out []fakeSignalRow
		for subject, state := range f.states {
			if wanted[subject] {
				out = append(out, fakeSignalRow{subject: subject, state: state})
			}
		}
		slices.SortFunc(out, func(a, b fakeSignalRow) int { return strings.Compare(a.subject, b.subject) })
		return &fakeSignalRows{rows: out}, nil
	case lockSignalStatesWithActiveSQL:
		f.stateReads++
		subjects := args[1].([]string)
		limit := args[2].(int)
		wanted := make(map[string]bool, len(subjects))
		for _, s := range subjects {
			wanted[s] = true
		}
		var activeKeys []string
		for subject, state := range f.states {
			if state.active {
				activeKeys = append(activeKeys, subject)
			}
		}
		slices.Sort(activeKeys)
		if len(activeKeys) > limit {
			activeKeys = activeKeys[:limit]
		}
		for _, s := range activeKeys {
			wanted[s] = true
		}
		var out []fakeSignalRow
		for subject, state := range f.states {
			if wanted[subject] {
				out = append(out, fakeSignalRow{subject: subject, state: state})
			}
		}
		slices.SortFunc(out, func(a, b fakeSignalRow) int { return strings.Compare(a.subject, b.subject) })
		return &fakeSignalRows{rows: out}, nil
	default:
		return nil, fmt.Errorf("unexpected query: %s", sql)
	}
}

func (f *fakeSignalTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch sql {
	case upsertSignalStatesSQL:
		f.stateWrites++
		subjects := args[1].([]string)
		actives := args[2].([]bool)
		incidents := args[3].([]int64)
		lastTriggers := args[4].([]*time.Time)
		triggerPendings := args[5].([]bool)
		// Mirror PostgreSQL's rejection of duplicate ON CONFLICT DO UPDATE keys.
		seen := make(map[string]bool, len(subjects))
		for _, s := range subjects {
			if seen[s] {
				return pgconn.CommandTag{}, fmt.Errorf("ON CONFLICT DO UPDATE command cannot affect row a second time: %q", s)
			}
			seen[s] = true
		}
		f.lastUpserted = slices.Clone(subjects)
		for i, s := range subjects {
			f.states[s] = signalState{
				active:         actives[i],
				incident:       incidents[i],
				lastTriggerAt:  lastTriggers[i],
				triggerPending: triggerPendings[i],
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(subjects))), nil
	case insertSignalDeliveriesSQL:
		f.deliveryWrites++
		ruleID := args[0].(string)
		ids := args[1].([]string)
		events := args[2].([]string)
		dedupKeys := args[3].([]string)
		resolveds := args[4].([]bool)
		payloads := args[5].([][]byte)
		inserted := 0
		for i := range ids {
			key := fmt.Sprintf("%s|%s|%t", ruleID, dedupKeys[i], resolveds[i])
			if f.dedupSeen[key] {
				continue
			}
			f.dedupSeen[key] = true
			f.deliveries = append(f.deliveries, recordedDelivery{
				id:       ids[i],
				ruleID:   ruleID,
				event:    events[i],
				dedupKey: dedupKeys[i],
				resolved: resolveds[i],
				payload:  payloads[i],
			})
			inserted++
		}
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", inserted)), nil
	case upsertAlertFindingsSQL:
		ids := args[0].([]string)
		f.findingsUpserted += len(ids)
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(ids))), nil
	case resolveAlertFindingsSQL:
		ruleIDs := args[0].([]string)
		f.findingsResolved += len(ruleIDs)
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", len(ruleIDs))), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", sql)
	}
}

func testSignalEnv(now time.Time, logBuf *bytes.Buffer) signalEnv {
	var seq int
	w := io.Discard
	if logBuf != nil {
		w = logBuf
	}
	return signalEnv{
		now:        now,
		silenceNow: now,
		log:        slog.New(slog.NewTextHandler(w, nil)),
		newID: func() string {
			seq++
			return fmt.Sprintf("00000000-0000-0000-0000-%012d", seq)
		},
		workerClock: func() time.Time { return now },
	}
}

func TestSignalsBatchQuiet500Subjects(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-10 * time.Second)
	initial := make(map[string]signalState, 5)
	for i := range 5 {
		initial[fmt.Sprintf("subj-%04d", i)] = signalState{active: true, incident: 1, lastTriggerAt: &recent}
	}
	tx := newFakeSignalTx(initial)
	readings := make([]notificationSignal, 500)
	for i := range 500 {
		readings[i] = notificationSignal{
			subject: fmt.Sprintf("subj-%04d", i),
			reading: observedReading(i < 5),
		}
	}
	eval := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return readings, nil
		},
		recoversMissing: true,
	}, 300)
	claimed, err := eval(context.Background(), tx, signalRule{id: "rule-1", name: "quiet", event: EventProviderCircuitOpen}, testSignalEnv(now, nil))
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Fatalf("claimed=%d, want 0", claimed)
	}
	if tx.stateReads != 1 || tx.stateWrites != 0 || tx.deliveryWrites != 0 {
		t.Fatalf("queries=(reads=%d, stateWrites=%d, deliveryWrites=%d), want (1, 0, 0)", tx.stateReads, tx.stateWrites, tx.deliveryWrites)
	}
}

func TestSignalsBatchMixedTriggersAndRecoveries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	prior := now.Add(-time.Hour)
	initial := make(map[string]signalState, 5)
	for i := range 5 {
		initial[fmt.Sprintf("subj-%04d", i)] = signalState{active: true, incident: 2, lastTriggerAt: &prior}
	}
	tx := newFakeSignalTx(initial)
	readings := make([]notificationSignal, 500)
	// Supply readings in reverse order to verify deterministic sorting of upserts.
	for i := range 500 {
		idx := 499 - i
		readings[i] = notificationSignal{
			subject: fmt.Sprintf("subj-%04d", idx),
			reading: observedReading(idx >= 5 && idx < 25),
		}
	}
	eval := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return readings, nil
		},
		recoversMissing: true,
		announce:        announcePolicy{recoveryEvent: EventProviderCircuitClosed},
	}, 300)
	claimed, err := eval(context.Background(), tx, signalRule{id: "rule-1", name: "mixed", event: EventProviderCircuitOpen, hasDestination: true}, testSignalEnv(now, nil))
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 25 {
		t.Fatalf("claimed=%d, want 25", claimed)
	}
	if tx.stateReads != 1 || tx.stateWrites != 1 || tx.deliveryWrites != 1 {
		t.Fatalf("queries=(reads=%d, stateWrites=%d, deliveryWrites=%d), want (1, 1, 1)", tx.stateReads, tx.stateWrites, tx.deliveryWrites)
	}
	if len(tx.lastUpserted) != 25 || !slices.IsSorted(tx.lastUpserted) {
		t.Fatalf("upserted subjects count=%d sorted=%t, want 25 sorted", len(tx.lastUpserted), slices.IsSorted(tx.lastUpserted))
	}
	for i := range 5 {
		st := tx.states[fmt.Sprintf("subj-%04d", i)]
		if st.active || st.incident != 2 {
			t.Fatalf("recovered subject %d state=%+v, want active=false incident=2", i, st)
		}
	}
	for i := 5; i < 25; i++ {
		st := tx.states[fmt.Sprintf("subj-%04d", i)]
		if !st.active || st.incident != 1 || st.lastTriggerAt == nil || !st.lastTriggerAt.Equal(now) {
			t.Fatalf("triggered subject %d state=%+v, want active=true incident=1 lastTriggerAt=%s", i, st, now)
		}
	}
	if len(tx.states) != 25 {
		t.Fatalf("persisted state rows=%d, want 25 (quiet subjects must not be inserted)", len(tx.states))
	}
}

func TestSignalsBatchQueryCountDoesNotScaleWithSubjects(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	run := func(n int, triggerCount int) int {
		tx := newFakeSignalTx(nil)
		readings := make([]notificationSignal, n)
		for i := range n {
			readings[i] = notificationSignal{
				subject: fmt.Sprintf("subj-%04d", i),
				reading: observedReading(i < triggerCount),
			}
		}
		eval := signals(signalSource{
			read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
				return readings, nil
			},
		}, 300)
		if _, err := eval(context.Background(), tx, signalRule{id: "rule-1", event: EventWorkerStale, hasDestination: true}, testSignalEnv(now, nil)); err != nil {
			t.Fatal(err)
		}
		return tx.totalQueries()
	}
	if q10, q500 := run(10, 0), run(500, 0); q10 != 1 || q500 != 1 {
		t.Fatalf("quiet query counts: n=10 -> %d, n=500 -> %d; want constant 1", q10, q500)
	}
	if q10, q500 := run(10, 5), run(500, 250); q10 != 3 || q500 != 3 {
		t.Fatalf("active query counts: n=10 -> %d, n=500 -> %d; want constant 3", q10, q500)
	}
}

func TestSignalsBatchDuplicateReadings(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	tx := newFakeSignalTx(nil)
	// Same subject triggers, then triggers again (same dedup_key at cooldown=0), then recovers.
	readings := []notificationSignal{
		{subject: "dup", reading: observedReading(true)},
		{subject: "dup", reading: observedReading(true)},
		{subject: "dup", reading: observedReading(false)},
	}
	eval := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return readings, nil
		},
	}, 0)
	claimed, err := eval(context.Background(), tx, signalRule{id: "rule-1", event: EventWorkerStale, hasDestination: true}, testSignalEnv(now, nil))
	if err != nil {
		t.Fatal(err)
	}
	// First trigger + recovery insert; duplicate trigger at same timestamp hits ON CONFLICT DO NOTHING.
	if claimed != 2 {
		t.Fatalf("claimed=%d, want 2", claimed)
	}
	if len(tx.lastUpserted) != 1 || tx.lastUpserted[0] != "dup" {
		t.Fatalf("upserted=%v, want [dup]", tx.lastUpserted)
	}
	st := tx.states["dup"]
	if st.active || st.incident != 1 {
		t.Fatalf("final state=%+v, want active=false incident=1", st)
	}
}

func TestSignalsBatchRecoversMissingAndPreservesUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-10 * time.Second)
	tx := newFakeSignalTx(map[string]signalState{
		"still-active": {active: true, incident: 1, lastTriggerAt: &recent},
		"unknown-now":  {active: true, incident: 1, lastTriggerAt: &recent},
		"disappeared":  {active: true, incident: 3, lastTriggerAt: &recent},
	})
	readings := []notificationSignal{
		{subject: "still-active", reading: observedReading(true)},
		{subject: "unknown-now", reading: reading{kind: readingUnknown}},
	}
	eval := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return readings, nil
		},
		recoversMissing: true,
		announce:        announcePolicy{recoveryEvent: EventProviderCircuitClosed},
	}, 300)
	claimed, err := eval(context.Background(), tx, signalRule{id: "rule-1", event: EventProviderCircuitOpen, hasDestination: true}, testSignalEnv(now, nil))
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 1 {
		t.Fatalf("claimed=%d, want 1", claimed)
	}
	if !tx.states["unknown-now"].active {
		t.Fatalf("unknown-now was recovered despite being present in readings")
	}
	if tx.states["disappeared"].active || tx.states["disappeared"].incident != 3 {
		t.Fatalf("disappeared state=%+v, want active=false incident=3", tx.states["disappeared"])
	}
	if len(tx.deliveries) != 1 || !tx.deliveries[0].resolved || tx.deliveries[0].event != string(EventProviderCircuitClosed) {
		t.Fatalf("deliveries=%+v, want 1 resolved circuit closed delivery", tx.deliveries)
	}
}

func TestSignalsBatchRecoveryScopeLimitWarnsAndContinues(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-10 * time.Second)
	initial := make(map[string]signalState, signalScopeLimit+1)
	for i := range signalScopeLimit + 1 {
		initial[fmt.Sprintf("active-%05d", i)] = signalState{active: true, incident: 1, lastTriggerAt: &recent}
	}
	tx := newFakeSignalTx(initial)
	var logs bytes.Buffer
	eval := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return []notificationSignal{{subject: "new-breach", reading: observedReading(true)}}, nil
		},
		recoversMissing: true,
	}, 300)
	claimed, err := eval(context.Background(), tx, signalRule{id: "rule-1", event: EventBudgetExhausted, hasDestination: true}, testSignalEnv(now, &logs))
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 1 {
		t.Fatalf("claimed=%d, want 1 (reading still processed while recovery skipped)", claimed)
	}
	if !strings.Contains(logs.String(), "exceeds recovery scope") {
		t.Fatalf("expected recovery scope warning in logs, got %q", logs.String())
	}
}

func TestSignalsBatchRouteLatencySilenceWindow(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Minute)
	rule := signalRule{
		id:             "rule-latency",
		name:           "latency",
		event:          EventRouteLatency,
		hasDestination: true,
		silence:        silenceWindow{startsAt: &start, endsAt: &end},
	}
	tx := newFakeSignalTx(nil)
	runAt := func(at time.Time, readings []notificationSignal) int {
		t.Helper()
		eval := signals(signalSource{
			read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
				return readings, nil
			},
			recoversMissing: true,
		}, 900)
		claimed, err := eval(context.Background(), tx, rule, testSignalEnv(at, nil))
		if err != nil {
			t.Fatal(err)
		}
		return claimed
	}

	// Pass 1 (muted): both routes breach -> persisted as triggerPending, 0 deliveries.
	if c := runAt(start.Add(time.Minute), []notificationSignal{
		{subject: "route-a", reading: observedReading(true)},
		{subject: "route-b", reading: observedReading(true)},
	}); c != 0 {
		t.Fatalf("muted trigger claimed=%d, want 0", c)
	}
	if !tx.states["route-a"].triggerPending || tx.states["route-a"].lastTriggerAt != nil {
		t.Fatalf("route-a state=%+v, want triggerPending=true lastTriggerAt=nil", tx.states["route-a"])
	}
	if tx.stateWrites != 1 || tx.deliveryWrites != 0 {
		t.Fatalf("after muted trigger: writes=(%d,%d), want (1,0)", tx.stateWrites, tx.deliveryWrites)
	}

	// Pass 2 (still muted, still breaching): 0 writes.
	if c := runAt(start.Add(2*time.Minute), []notificationSignal{
		{subject: "route-a", reading: observedReading(true)},
		{subject: "route-b", reading: observedReading(true)},
	}); c != 0 {
		t.Fatalf("steady muted claimed=%d, want 0", c)
	}
	if tx.stateWrites != 1 || tx.deliveryWrites != 0 {
		t.Fatalf("steady muted should perform 0 writes, got writes=(%d,%d)", tx.stateWrites, tx.deliveryWrites)
	}

	// Pass 3 (still muted, route-b recovers): route-b cleared without delivery.
	if c := runAt(start.Add(3*time.Minute), []notificationSignal{
		{subject: "route-a", reading: observedReading(true)},
		{subject: "route-b", reading: observedReading(false)},
	}); c != 0 {
		t.Fatalf("muted recovery claimed=%d, want 0", c)
	}
	if tx.states["route-b"].active || tx.states["route-b"].triggerPending {
		t.Fatalf("route-b state=%+v, want active=false triggerPending=false", tx.states["route-b"])
	}
	if tx.deliveryWrites != 0 {
		t.Fatalf("muted recovery should not write deliveries, got %d", tx.deliveryWrites)
	}

	// Pass 4 (after silence window ends): route-a still breaching -> fires immediately.
	if c := runAt(end.Add(time.Minute), []notificationSignal{
		{subject: "route-a", reading: observedReading(true)},
		{subject: "route-b", reading: observedReading(false)},
	}); c != 1 {
		t.Fatalf("post-silence trigger claimed=%d, want 1", c)
	}
	if tx.states["route-a"].triggerPending || tx.states["route-a"].lastTriggerAt == nil {
		t.Fatalf("route-a post-silence state=%+v, want triggerPending=false lastTriggerAt!=nil", tx.states["route-a"])
	}
}

func TestSignalsBatchErrorsAndPolicies(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	for _, sentinel := range []error{errSignalLimit, errSignalUnavailable} {
		tx := newFakeSignalTx(nil)
		var logs bytes.Buffer
		eval := signals(signalSource{
			read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
				return nil, sentinel
			},
		}, 60)
		claimed, err := eval(context.Background(), tx, signalRule{id: "r", event: EventWorkerStale}, testSignalEnv(now, &logs))
		if err != nil || claimed != 0 || tx.totalQueries() != 0 {
			t.Fatalf("sentinel %v: claimed=%d err=%v queries=%d", sentinel, claimed, err, tx.totalQueries())
		}
	}

	// Incident counter exhaustion fails before writing anything.
	tx := newFakeSignalTx(map[string]signalState{
		"maxed": {active: false, incident: math.MaxInt64},
	})
	eval := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return []notificationSignal{{subject: "maxed", reading: observedReading(true)}}, nil
		},
	}, 60)
	if _, err := eval(context.Background(), tx, signalRule{id: "r", event: EventWorkerStale}, testSignalEnv(now, nil)); err == nil {
		t.Fatal("expected incident counter exhaustion error, got nil")
	}
	if tx.stateWrites != 0 || tx.deliveryWrites != 0 {
		t.Fatalf("expected 0 writes on transition error, got (%d,%d)", tx.stateWrites, tx.deliveryWrites)
	}

	// Recovery-only announce policy suppresses trigger delivery but persists active state, then announces recovery.
	txRec := newFakeSignalTx(nil)
	evalRec := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return []notificationSignal{{subject: "p1", reading: observedReading(true)}}, nil
		},
		announce: announcePolicy{recoveryOnly: true},
	}, 300)
	if c, err := evalRec(context.Background(), txRec, signalRule{id: "r", event: EventProviderCircuitClosed, hasDestination: true}, testSignalEnv(now, nil)); err != nil || c != 0 || txRec.deliveryWrites != 0 || !txRec.states["p1"].active {
		t.Fatalf("recoveryOnly trigger: claimed=%d err=%v deliveryWrites=%d state=%+v", c, err, txRec.deliveryWrites, txRec.states["p1"])
	}
	evalRec2 := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return []notificationSignal{{subject: "p1", reading: observedReading(false)}}, nil
		},
		announce: announcePolicy{recoveryOnly: true},
	}, 300)
	if c, err := evalRec2(context.Background(), txRec, signalRule{id: "r", event: EventProviderCircuitClosed, hasDestination: true}, testSignalEnv(now.Add(time.Minute), nil)); err != nil || c != 1 || len(txRec.deliveries) != 1 || !txRec.deliveries[0].resolved {
		t.Fatalf("recoveryOnly recovery: claimed=%d err=%v deliveries=%+v", c, err, txRec.deliveries)
	}
}

func TestSignalsBatchInAppOnlyWithoutDestination(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	tx := newFakeSignalTx(nil)
	rule := signalRule{id: "rule-in-app", name: "in-app latency", event: EventRouteLatency, hasDestination: false}
	evalTrigger := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return []notificationSignal{{subject: "route-1", reading: observedReading(true)}}, nil
		},
	}, 300)
	claimed, err := evalTrigger(context.Background(), tx, rule, testSignalEnv(now, nil))
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 1 || tx.findingsUpserted != 1 || tx.deliveryWrites != 0 || len(tx.deliveries) != 0 {
		t.Fatalf("trigger without destination: claimed=%d findingsUpserted=%d deliveryWrites=%d deliveries=%d",
			claimed, tx.findingsUpserted, tx.deliveryWrites, len(tx.deliveries))
	}
	evalRecover := signals(signalSource{
		read: func(context.Context, pgx.Tx, signalRule, signalEnv) ([]notificationSignal, error) {
			return []notificationSignal{{subject: "route-1", reading: observedReading(false)}}, nil
		},
	}, 300)
	claimed, err = evalRecover(context.Background(), tx, rule, testSignalEnv(now.Add(time.Minute), nil))
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 1 || tx.findingsResolved != 1 || tx.deliveryWrites != 0 || len(tx.deliveries) != 0 {
		t.Fatalf("recovery without destination: claimed=%d findingsResolved=%d deliveryWrites=%d deliveries=%d",
			claimed, tx.findingsResolved, tx.deliveryWrites, len(tx.deliveries))
	}
}
