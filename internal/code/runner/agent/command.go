package agent

import (
	"context"
	"errors"
	"slices"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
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
	if errors.Is(err, errExpired) {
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
	case protocol.KindInspect:
		return protocol.Result{}, nil
	case protocol.KindStart, protocol.KindAnswer, protocol.KindCancel:
		if p.SignedIn || (!local && (a.cfg.Pairing.Placement == protocol.Paired || a.identity != "")) {
			return protocol.Result{}, errInvalid
		}
		return a.signIn(ctx, in)
	case protocol.KindRefresh:
		if a.login != nil || !p.SignedIn && a.identity != "" {
			return protocol.Result{}, errInvalid
		}
		return protocol.Result{}, a.refresh(ctx)
	}
	if !p.SignedIn {
		return protocol.Result{}, errInvalid
	}
	switch {
	case in.Kind == protocol.KindUsage && p.Usage:
		a.quota = nil
		usage, err := accountCall[struct {
			protocol.UsageResult
			Error string
		}](ctx, a.rpc, "usage", account{Provider: p.ID, Account: p.ID, Asked: true})
		if usage.SignIn == "expired" {
			return protocol.Result{}, errExpired
		}
		if err != nil || usage.Error != "" {
			return protocol.Result{}, errFailed
		}
		if usage.Windows == nil {
			usage.Windows = []protocol.UsageWindow{}
		}
		a.quota = &usage.UsageResult
		return protocol.Result{}, nil
	case in.Kind == protocol.KindAction && p.Actions && a.quota != nil && in.ActionID != "" && slices.ContainsFunc(a.quota.Actions, func(item protocol.UsageAction) bool { return item.ID == in.ActionID }):
		a.quota = nil
		result, err := accountCall[struct{ Message, URL string }](ctx, a.rpc, "action", account{Provider: p.ID, Account: p.ID, ID: in.ActionID})
		return protocol.Result{Message: result.Message, URL: result.URL}, err
	case in.Kind == protocol.KindCheckin && p.Checkin:
		a.quota = nil
		result, err := accountCall[struct{ Message string }](ctx, a.rpc, "checkin", account{Provider: p.ID, Account: p.ID})
		return protocol.Result{Message: result.Message}, err
	case in.Kind == protocol.KindRenew && p.Renews:
		result, err := accountCall[struct {
			Gone  bool
			Error string
		}](ctx, a.rpc, "keepSignedIn", account{Provider: p.ID, Account: p.ID})
		if result.Gone {
			return protocol.Result{}, errExpired
		}
		if result.Error != "" {
			return protocol.Result{}, errFailed
		}
		return protocol.Result{}, err
	default:
		return protocol.Result{}, errInvalid
	}
}

func (a *Agent) refresh(ctx context.Context) error {
	p, err := listProvider(ctx, a.rpc, a.current.ID)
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
