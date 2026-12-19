package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type recordingExecer struct {
	calls     int
	ctxErrs   []error
	deadlines []bool
	outcomes  []Outcome
}

func (r *recordingExecer) Exec(ctx context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	r.calls++
	r.ctxErrs = append(r.ctxErrs, ctx.Err())
	_, hasDeadline := ctx.Deadline()
	r.deadlines = append(r.deadlines, hasDeadline)
	if len(args) >= 6 {
		successes, _ := args[3].(int64)
		failures, _ := args[4].(int64)
		skipped, _ := args[5].(int64)
		switch {
		case successes == 1:
			r.outcomes = append(r.outcomes, OutcomeSuccess)
		case failures == 1:
			r.outcomes = append(r.outcomes, OutcomeFailure)
		case skipped == 1:
			r.outcomes = append(r.outcomes, OutcomeSkipped)
		}
	}
	return pgconn.CommandTag{}, nil
}

func TestRunExitsImmediatelyWhenPreCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ran := false
	exec := &recordingExecer{}

	Run(ctx, Loop{
		Task:     TaskNotificationDelivery,
		Interval: time.Hour,
		Health:   exec,
		Pass: func(_ context.Context) (bool, error) {
			ran = true
			return false, errors.New("should not run")
		},
	})

	if ran || exec.calls != 0 {
		t.Fatalf("pre-cancelled Run executed pass=%t checkpoints=%d, want neither", ran, exec.calls)
	}
}
