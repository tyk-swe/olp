package notifications

import (
	"time"
)

type silenceWindow struct {
	startsAt, endsAt *time.Time
}

func (w silenceWindow) active(now time.Time) bool {
	return w.startsAt != nil && w.endsAt != nil && !now.Before(*w.startsAt) && now.Before(*w.endsAt)
}

func (r signalRule) transition(current signalState, reading reading, policy announce, env signalEnv, cooldown time.Duration) (signalTransition, error) {
	if r.event != EventRouteLatency {
		return transitionSignal(current, reading, policy, env.now, cooldown)
	}
	muted := r.silence.active(env.silenceNow)
	next, err := transitionSignal(current, reading, policy, env.now, latencyCooldown(current, muted, cooldown))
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

func latencyCooldown(current signalState, muted bool, cooldown time.Duration) time.Duration {
	if muted || current.triggerPending {
		return 0
	}
	return cooldown
}
