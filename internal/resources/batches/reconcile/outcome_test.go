package reconcile

import (
	"reflect"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
)

func TestBackoffBounds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		attempt     int
		poll, retry time.Duration
	}{{0, 30, 5}, {1, 30, 5}, {2, 60, 10}, {5, 480, 80}, {6, 600, 160}, {7, 600, 300}, {1000, 600, 300}} {
		if p, r := pollBackoff(tc.attempt), errorBackoff(tc.attempt); p != tc.poll*time.Second || r != tc.retry*time.Second {
			t.Errorf("attempt %d poll %v retry %v", tc.attempt, p, r)
		}
	}
}

func TestAdoptedExpected(t *testing.T) {
	t.Parallel()

	zero, n := new(int64), new(int64(8))
	for _, tc := range []struct {
		stored, reported *int64
		terminal         bool
		want             *int64
	}{
		{nil, nil, true, nil},
		{nil, zero, false, nil},
		{nil, zero, true, zero},
		{nil, n, false, n},
		{n, zero, true, n},
		{zero, n, true, zero},
	} {
		got := adoptedExpected(batches.Settlement{Intent: batches.Intent{ExpectedResults: tc.stored}}, upstream.Snapshot{Expected: tc.reported, Terminal: tc.terminal})
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("expected count changed for %+v", tc)
		}
	}
}
