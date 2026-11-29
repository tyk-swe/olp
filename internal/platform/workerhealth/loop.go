package workerhealth

import (
	"context"
	"log/slog"
	"time"
)

type Loop struct {
	Task               Task
	Interval           time.Duration
	Budget             time.Duration
	Health             Execer
	Log                *slog.Logger
	Pass               func(context.Context) (progress bool, err error)
	PassOutcome        func(context.Context) (outcome Outcome, progress bool)
	Checkpoint         func(context.Context, Outcome, bool) error
	ContinueOnProgress bool
}

const checkpointWindow = 2 * time.Second

func Run(ctx context.Context, loop Loop) {
	reporter := New(loop.Task, "")
	for {
		if ctx.Err() != nil {
			return
		}
		outcome, progress := runPass(ctx, loop)
		recordCheckpoint(ctx, reporter, loop, outcome, progress)
		if loop.ContinueOnProgress && outcome == OutcomeSuccess && progress && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(loop.Interval):
		}
	}
}

func runPass(ctx context.Context, loop Loop) (Outcome, bool) {
	passCtx := ctx
	if loop.Budget > 0 {
		var cancel context.CancelFunc
		passCtx, cancel = context.WithTimeout(ctx, loop.Budget)
		defer cancel()
	}
	if loop.PassOutcome != nil {
		return loop.PassOutcome(passCtx)
	}
	progress, err := loop.Pass(passCtx)
	if err == nil {
		return OutcomeSuccess, progress
	}
	if ctx.Err() == nil && loop.Log != nil {
		loop.Log.Warn("worker pass failed", "task", string(loop.Task), "code", "database")
	}
	return OutcomeFailure, progress
}

func recordCheckpoint(ctx context.Context, reporter Reporter, loop Loop, outcome Outcome, progress bool) {
	if loop.Checkpoint == nil && loop.Health == nil {
		return
	}
	checkpointCtx, done := context.WithTimeout(context.WithoutCancel(ctx), checkpointWindow)
	defer done()
	var err error
	if loop.Checkpoint != nil {
		err = loop.Checkpoint(checkpointCtx, outcome, progress)
	} else {
		err = reporter.Checkpoint(checkpointCtx, loop.Health, outcome, progress)
	}
	if err != nil && loop.Log != nil {
		loop.Log.Warn("worker checkpoint failed", "task", string(loop.Task), "code", "database")
	}
}
