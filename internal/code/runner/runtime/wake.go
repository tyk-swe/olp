package runtime

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/coordination"
)

func (r runner) canWake(explicit bool) error {
	if !r.authorized {
		return problem.Forbidden()
	}
	if !explicit && r.desired == protocol.DesiredStopped {
		return problem.Fail(409, "runner_stopped", "Start this runner before using it.")
	}
	return nil
}

func (o *Orchestrator) relayWake(parent context.Context, id string) error {
	if o.coord == nil {
		return ErrDisabled
	}
	ctx, cancel := context.WithTimeout(parent, o.config.WakeTimeout)
	defer cancel()
	r, err := o.runners.load(ctx, id)
	if err != nil {
		return err
	}
	if err := r.canWake(false); err != nil || r.online {
		return err
	}
	prefix := coordination.Namespace(o.config.InstallationID)
	events := make(chan string, 1)
	_, release, err := o.coord.Subscribe(ctx, prefix+"runner-ready:"+id, func(event string) { deliver(events, event) })
	if err != nil {
		return err
	}
	defer release()
	if _, err := o.coord.Do(ctx, "PUBLISH", prefix+"runner-wake", id); err != nil {
		return err
	}
	return waitReady(ctx, events)
}

func (o *Orchestrator) ListenForWakes(ctx context.Context) {
	if o.coord == nil || o.driver == nil {
		return
	}
	prefix := coordination.Namespace(o.config.InstallationID)
	for ctx.Err() == nil {
		lost, release, err := o.coord.Subscribe(ctx, prefix+"runner-wake", func(id string) {
			if ids.Valid(id) {
				go o.answerWake(ctx, id)
			}
		})
		if err == nil {
			select {
			case <-ctx.Done():
				release()
				return
			case err = <-lost:
				release()
			}
		}
		o.log.Warn("runner wake subscription failed", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (o *Orchestrator) answerWake(ctx context.Context, id string) {
	event := "ready"
	if err := o.EnsureOnline(ctx, id); err != nil {
		event = "error"
	}
	channel := coordination.Namespace(o.config.InstallationID) + "runner-ready:" + id
	if _, err := o.coord.Do(ctx, "PUBLISH", channel, event); err != nil && ctx.Err() == nil {
		o.log.Warn("runner wake reply failed", "error", err)
	}
}
