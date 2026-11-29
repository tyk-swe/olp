package workerhealth

import (
	"context"
	"errors"
	"slices"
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

func TestRunCheckpointsWithUncancelledBoundedContextOnShutdown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	exec := &recordingExecer{}

	Run(ctx, Loop{
		Task:     TaskGrantRefresh,
		Interval: time.Hour,
		Health:   exec,
		Pass: func(passCtx context.Context) (bool, error) {
			cancel()
			return true, passCtx.Err()
		},
	})

	if exec.calls != 1 {
		t.Fatalf("checkpoint calls = %d, want 1", exec.calls)
	}
	if exec.ctxErrs[0] != nil {
		t.Fatalf("checkpoint ctx.Err() = %v, want nil despite parent cancellation", exec.ctxErrs[0])
	}
	if !exec.deadlines[0] {
		t.Fatal("checkpoint context had no deadline")
	}
	if !slices.Equal(exec.outcomes, []Outcome{OutcomeFailure}) {
		t.Fatalf("checkpoint outcomes = %v, want [OutcomeFailure]", exec.outcomes)
	}
}

func TestRunSupportsPassOutcomeAndContinueOnProgress(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	exec := &recordingExecer{}
	passes := 0

	Run(ctx, Loop{
		Task:               TaskManagedExportDelivery,
		Interval:           time.Hour,
		Budget:             time.Second,
		Health:             exec,
		ContinueOnProgress: true,
		PassOutcome: func(_ context.Context) (Outcome, bool) {
			passes++
			if passes == 1 {
				return OutcomeSuccess, true
			}
			cancel()
			return OutcomeSkipped, false
		},
	})

	if passes != 2 {
		t.Fatalf("passes = %d, want 2 (immediate continuation after progress, then wait until cancelled)", passes)
	}
	if !slices.Equal(exec.outcomes, []Outcome{OutcomeSuccess, OutcomeSkipped}) {
		t.Fatalf("checkpoint outcomes = %v, want [OutcomeSuccess OutcomeSkipped]", exec.outcomes)
	}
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

func TestRunCustomCheckpointReceivesUncancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var checkpointErr error
	var gotOutcome Outcome
	var gotProgress bool
	calls := 0

	Run(ctx, Loop{
		Task:     TaskRetainedSettlement,
		Interval: time.Hour,
		PassOutcome: func(_ context.Context) (Outcome, bool) {
			cancel()
			return OutcomeSuccess, true
		},
		Checkpoint: func(checkpointCtx context.Context, outcome Outcome, progress bool) error {
			calls++
			checkpointErr = checkpointCtx.Err()
			gotOutcome = outcome
			gotProgress = progress
			return nil
		},
	})

	if calls != 1 || checkpointErr != nil || gotOutcome != OutcomeSuccess || !gotProgress {
		t.Fatalf("custom checkpoint calls=%d ctxErr=%v outcome=%v progress=%t", calls, checkpointErr, gotOutcome, gotProgress)
	}
}
