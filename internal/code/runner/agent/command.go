package agent

import (
	"context"
	"errors"
	"slices"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
)

func (a *Agent) Command(ctx context.Context, in protocol.Command) (protocol.Snapshot, error) {
	if !a.enter(ctx) {
		return protocol.Snapshot{}, errInvalid
	}
	defer a.leave()
	return a.command(ctx, in, true)
}

func (a *Agent) command(ctx context.Context, in protocol.Command, local bool) (protocol.Snapshot, error) {
	if a.rpc == nil {
		return protocol.Snapshot{}, errInvalid
	}
	result, err := a.run(ctx, in, local)
	if errors.Is(err, provider.ErrExpired) {
		a.expire()
		return a.snapshot(protocol.Result{})
	}
	if a.syncExpiry() {
		return a.snapshot(protocol.Result{})
	}
	if err != nil {
		if errors.Is(err, errInvalid) {
			return protocol.Snapshot{}, errInvalid
		}
		return protocol.Snapshot{}, errFailed
	}
	return a.snapshot(result)
}

func (a *Agent) run(ctx context.Context, in protocol.Command, local bool) (protocol.Result, error) {
	p := a.current
	switch in.Kind {
	case "inspect":
		return protocol.Result{}, nil
	case "start", "answer", "cancel":
		if p.SignedIn || (!local && (a.cfg.Pairing.Placement == protocol.Paired || a.identity != "")) {
			return protocol.Result{}, errInvalid
		}
		return a.signIn(ctx, in)
	case "refresh":
		if a.login != nil || !p.SignedIn && a.identity != "" {
			return protocol.Result{}, errInvalid
		}
		return protocol.Result{}, a.refresh(ctx)
	}
	if !p.SignedIn {
		return protocol.Result{}, errInvalid
	}
	switch {
	case in.Kind == "usage" && p.Usage:
		a.quota = nil
		usage, err := provider.Usage(ctx, a.rpc, p.ID)
		if usage.SignIn == "expired" {
			return protocol.Result{}, provider.ErrExpired
		}
		if err != nil {
			return protocol.Result{}, errFailed
		}
		if usage.Windows == nil {
			usage.Windows = []provider.UsageWindow{}
		}
		a.quota = &usage
		return protocol.Result{}, nil
	case in.Kind == "action" && p.Actions && a.quota != nil && in.ActionID != "" && slices.ContainsFunc(a.quota.Actions, func(item provider.UsageAction) bool { return item.ID == in.ActionID }):
		a.quota = nil
		result, err := provider.Action(ctx, a.rpc, p.ID, in.ActionID)
		return protocol.Result{Message: result.Message, URL: result.URL}, err
	case in.Kind == "checkin" && p.Checkin:
		a.quota = nil
		result, err := provider.Checkin(ctx, a.rpc, p.ID)
		return protocol.Result{Message: result.Message}, err
	case in.Kind == "renew" && p.Renews:
		result, err := provider.KeepSignedIn(ctx, a.rpc, p.ID)
		if result.Gone {
			return protocol.Result{}, provider.ErrExpired
		}
		return protocol.Result{}, err
	default:
		return protocol.Result{}, errInvalid
	}
}

func (a *Agent) refresh(ctx context.Context) error {
	p, err := provider.List(ctx, a.rpc, a.current.ID)
	if err != nil || p.SignedIn && !a.current.SignedIn {
		return errFailed
	}
	if !a.verifyIdentity(p) {
		return nil
	}
	if p.FellBack && a.current.SignedIn && p.SignedIn && len(a.current.Models) > 0 {
		a.current.FellBack = true
		return nil
	}
	a.current = p
	a.quota = nil
	return nil
}
