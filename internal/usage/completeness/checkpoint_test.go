package completeness

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
)

func TestInstanceLabels(t *testing.T) {
	t.Parallel()

	prefix := strings.Repeat("界", 66)
	for host, want := range map[string]string{
		" \n\xff ":    "olp",
		" Node\x00A ": "NodeA",
		prefix + "éa": prefix + "é",
		prefix + "界a": prefix,
	} {
		if got := gatewayInstanceLabel(host); got != want {
			t.Errorf("%q became %q, want %q", host, got, want)
		}
	}
	epoch := uuid.MustParse("01234567-89ab-cdef-0123-456789abcdef")
	for host, label := range map[string]string{"": "olp", "X.界_3": "x--_3", strings.Repeat("A", 49): strings.Repeat("a", 48)} {
		if got := ProcessName(host, 17, epoch); got != label+"-17-0123456789abcdef0123456789abcdef" {
			t.Errorf("process name %q", got)
		}
	}
}

func TestCheckpointAccounting(t *testing.T) {
	t.Parallel()

	const epoch = "01234567-89ab-cdef-0123-456789abcdef"
	for _, tc := range []struct {
		s                 Snapshot
		pending, lost     int64
		complete, drained bool
	}{
		{Snapshot{Accepted: 5, Persisted: 2}, 3, 0, true, false},
		{Snapshot{Accepted: 5, Persisted: 2, Abandoned: 1, Dropped: 7}, 2, 8, false, false},
		{Snapshot{Closed: true, Accepted: 3, Persisted: 2, Abandoned: 1}, 0, 1, false, true},
		{Snapshot{Closed: true, Accepted: 1}, 1, 0, false, false},
		{Snapshot{Unclean: true}, 0, 0, false, false},
		{Snapshot{Accepted: 1, Abandoned: 1}, 0, 1, false, false},
		{Snapshot{Retrying: true}, 0, 0, false, false},
		{Snapshot{Closed: true, Unclean: true}, 0, 0, false, false},
		{Snapshot{Dropped: 2}, 0, 2, false, false},
	} {
		s := tc.s
		s.ProcessEpoch = strings.ToUpper(epoch)
		if s.Pending() != tc.pending || s.Lost() != tc.lost || s.Complete() != tc.complete || s.GracefullyDrained() != tc.drained {
			t.Errorf("incorrect accounting for %+v", s)
		}
		label, id, err := validateCheckpoint(" gw ", s, tc.drained)
		if err != nil || label != "gw" || id != epoch {
			t.Fatalf("valid checkpoint %q %q %v", label, id, err)
		}
		if _, _, err := validateCheckpoint("gw", s, true); !tc.drained && !errors.Is(err, ErrInvalidCheckpoint) {
			t.Errorf("graceful close %+v: %v", s, err)
		}
	}
	for _, s := range []Snapshot{
		{Accepted: -1},
		{Persisted: -1},
		{Dropped: -1},
		{Abandoned: -1},
		{Persisted: 1},
		{Accepted: 2, Persisted: 1, Abandoned: 2},
	} {
		s.ProcessEpoch = epoch
		if _, _, err := validateCheckpoint("gw", s, false); !errors.Is(err, ErrInvalidCheckpoint) {
			t.Errorf("invalid counters %+v: %v", s, err)
		}
	}
	for _, label := range []string{" ", "a\nb", strings.Repeat("界", 67)} {
		if _, _, err := validateCheckpoint(label, Snapshot{ProcessEpoch: epoch}, false); !errors.Is(err, ErrInvalidCheckpoint) {
			t.Errorf("invalid label %q: %v", label, err)
		}
	}
	if _, _, err := validateCheckpoint("gw", Snapshot{ProcessEpoch: "bad"}, false); !errors.Is(err, ErrInvalidCheckpoint) {
		t.Errorf("invalid epoch: %v", err)
	}
}

func TestLossWindowsAndTotals(t *testing.T) {
	t.Parallel()

	start, loss, checkpoint := time.Unix(1, 0), time.Unix(2, 0), time.Unix(3, 0)
	s := Snapshot{StartedAt: start, FirstLossAt: &loss}
	if lossWindowStart(s, true, checkpoint) != loss || lossWindowStart(s, false, checkpoint) != checkpoint ||
		lossWindowStart(s, false, start) != loss ||
		lossWindowStart(Snapshot{StartedAt: start}, true, checkpoint) != start {
		t.Fatal("incorrect loss window across restart or checkpoint")
	}
	var c LossCounters
	c.Record(LossReport{ReportedEvents: 3, ReportedDropped: 2, ReportedAbandoned: 1})
	c.Record(LossReport{ReportedEvents: 4, ReportedAbandoned: 4, ProcessEpochChanged: true})
	if events, dropped, abandoned := c.Totals(); events != 7 || dropped != 2 || abandoned != 5 {
		t.Errorf("totals %d %d %d", events, dropped, abandoned)
	}
}

func TestEpochLifecycle(t *testing.T) {
	t.Parallel()

	at := new(time.Unix(1, 0))
	for want, e := range map[EpochState]GatewayEpoch{
		EpochOpen:             {},
		EpochGracefullyClosed: {GracefullyClosedAt: at},
		EpochUnresolved:       {StaleDetectedAt: at},
		EpochAcknowledged:     {StaleDetectedAt: at, AcknowledgedAt: at},
	} {
		if state, ok := ParseEpochState(string(epochState(e))); !ok || state != want {
			t.Errorf("%+v became %q (%v)", e, state, ok)
		}
	}
	if _, ok := ParseEpochState("unknown"); ok {
		t.Error("accepted unknown epoch state")
	}
}

type healthRow struct {
	database.Queryer
	pending, lag    int64
	oldest, checked *time.Time
	err             error
}

func (r healthRow) QueryRow(context.Context, string, ...any) pgx.Row { return r }
func (r healthRow) Scan(dst ...any) error {
	if r.err != nil {
		return r.err
	}
	*dst[0].(*int64), *dst[1].(*int64) = r.pending, r.lag
	*dst[2].(**time.Time), *dst[3].(**time.Time) = r.oldest, r.checked
	return nil
}

func TestConsumerHealth(t *testing.T) {
	t.Parallel()

	now := time.Unix(100000, 0).In(time.FixedZone("local", 3600))
	boundary := now.Add(-ConsumerStaleAfter)
	for _, tc := range []struct {
		row   healthRow
		state ConsumerState
	}{
		{healthRow{pending: 1}, ConsumerUnknown},
		{healthRow{checked: &boundary}, ConsumerHealthy},
		{healthRow{checked: new(now.Add(time.Hour))}, ConsumerHealthy},
		{healthRow{checked: &now, lag: 1}, ConsumerBacklogged},
		{healthRow{checked: &now, pending: 3, oldest: &boundary}, ConsumerBacklogged},
		{healthRow{checked: new(boundary.Add(-1)), lag: 2}, ConsumerStale},
	} {
		r := tc.row
		got, err := ReadConsumerStatus(t.Context(), r, now)
		if err != nil || got.State != tc.state || got.Complete() != (tc.state == ConsumerHealthy) ||
			got.PendingEvents != r.pending || got.LagEvents != r.lag {
			t.Fatalf("%+v: %+v %v", r, got, err)
		}
		if r.checked == nil {
			if got.HeartbeatAgeSeconds != nil || got.CheckedAt != nil {
				t.Error("invented heartbeat")
			}
			continue
		}
		if got.CheckedAt == nil || *got.CheckedAt != r.checked.UTC() || got.HeartbeatAgeSeconds == nil ||
			*got.HeartbeatAgeSeconds != max(0, int64(now.Sub(*r.checked)/time.Second)) {
			t.Errorf("heartbeat %+v", got)
		}
		if r.oldest != nil && (got.OldestPendingAt == nil || *got.OldestPendingAt != r.oldest.UTC()) {
			t.Error("lost oldest pending time")
		}
	}
	for _, r := range []healthRow{{pending: -1}, {lag: -1}, {err: context.Canceled}} {
		if _, err := ReadConsumerStatus(t.Context(), r, now); err == nil || r.err != nil && !errors.Is(err, r.err) {
			t.Errorf("invalid sample %+v: %v", r, err)
		}
	}
}
