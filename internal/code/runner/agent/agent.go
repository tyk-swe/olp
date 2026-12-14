package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code/runner/host"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

type Config struct {
	Pairing    protocol.Pairing
	Spec       string
	Options    json.RawMessage
	Sandbox    sandbox.Config
	AccountDir string
}

type child interface {
	provider.RPC
	Done() <-chan struct{}
	TakeExpiry() bool
}

type Agent struct {
	lifetime context.Context
	cancel   context.CancelFunc
	gate     chan struct{}
	cfg      Config
	start    func(sandbox.Config) (child, func() error, error)
	stop     func() error
	rpc      child
	closed   bool
	state    string
	identity string
	mismatch bool
	current  provider.Provider
	login    *login
	quota    *provider.UsageResult
}

var (
	errInvalid = errors.New("invalid runner request")
	errFailed  = errors.New("provider operation failed")
)

func New(ctx context.Context, cfg Config) (*Agent, error) {
	options := bytes.Clone(cfg.Options)
	if len(options) == 0 {
		options = json.RawMessage("{}")
	}
	p := cfg.Pairing
	if p.SettingsDigest != protocol.Digest(options) || p.Provider == "" || cfg.Spec == "" {
		return nil, errInvalid
	}
	if p.Placement != protocol.Managed && (p.Placement != protocol.Paired || cfg.AccountDir == "") {
		return nil, errInvalid
	}
	config := cfg
	config.Options = options
	lifetime, cancel := context.WithCancel(ctx)
	start := func(c sandbox.Config) (child, func() error, error) {
		cmd, cleanup, err := c.Command(lifetime)
		if err != nil {
			return nil, nil, errFailed
		}
		h, err := host.StartForAccount(cmd, p.Provider)
		if err != nil {
			cleanup()
			return nil, nil, errFailed
		}
		return h, func() error { defer cleanup(); return h.Close() }, nil
	}
	return &Agent{lifetime: lifetime, cancel: cancel, gate: make(chan struct{}, 1), cfg: config, start: start}, nil
}

func (a *Agent) Context() context.Context { return a.lifetime }

func (a *Agent) expire() {
	a.current.SignedIn = false
	a.quota = nil
}

func (a *Agent) verifyIdentity(p provider.Provider) bool {
	if a.identity == "" {
		return true
	}
	observed := p.AccountIdentity(a.cfg.Pairing.Fingerprint)
	stored, err := uuid.Parse(a.identity)
	if observed == a.identity || observed == "" && err == nil && stored.Version() != 8 {
		return true
	}
	a.mismatch = true
	a.current = provider.Provider{ID: p.ID, Methods: p.Methods}
	a.quota = nil
	return false
}

func (a *Agent) syncExpiry() bool {
	if a.rpc == nil || !a.rpc.TakeExpiry() || !a.current.SignedIn {
		return false
	}
	a.expire()
	return true
}

func (a *Agent) enter(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case a.gate <- struct{}{}:
		if a.closed || ctx.Err() != nil || a.lifetime.Err() != nil {
			a.leave()
			return false
		}
		a.syncExpiry()
		return true
	}
}

func (a *Agent) leave() { <-a.gate }

func (a *Agent) Close() error {
	a.gate <- struct{}{}
	defer a.leave()
	if a.closed {
		return nil
	}
	a.closed = true
	a.cancel()
	a.login = nil
	var err error
	if a.stop != nil {
		err = a.stop()
	}
	if a.cfg.Pairing.Placement == protocol.Managed && a.state != "" {
		if cleanup := os.RemoveAll(a.state); cleanup != nil {
			return errFailed
		}
	}
	if err != nil {
		return errFailed
	}
	return nil
}

func (a *Agent) Initialize(ctx context.Context, in protocol.Initialize) (protocol.Snapshot, error) {
	if !a.enter(ctx) {
		return protocol.Snapshot{}, errInvalid
	}
	defer a.leave()
	return a.initialize(ctx, in)
}

func (a *Agent) initialize(ctx context.Context, in protocol.Initialize) (protocol.Snapshot, error) {
	if a.state != "" || in.Pairing != a.cfg.Pairing || len(in.State) > protocol.MaxState {
		return protocol.Snapshot{}, errInvalid
	}
	dir, id, err := a.cfg.prepare(in)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	a.state = dir
	cfg := a.cfg.Sandbox
	cfg.State = dir
	rpc, stop, err := a.start(cfg)
	if err != nil {
		return protocol.Snapshot{}, errFailed
	}
	a.stop = stop
	go func() {
		select {
		case <-rpc.Done():
			a.cancel()
		case <-a.lifetime.Done():
		}
	}()
	rows, err := provider.Init(ctx, rpc, a.cfg.Spec, a.cfg.Options)
	if err != nil {
		return protocol.Snapshot{}, errFailed
	}
	index := slices.IndexFunc(rows, func(p provider.Provider) bool { return p.ID == in.Pairing.Provider })
	if index < 0 || slices.ContainsFunc(rows, func(p provider.Provider) bool { return p.SignedIn && p.ID != in.Pairing.Provider }) {
		return protocol.Snapshot{}, errFailed
	}
	p := rows[index]
	if id == pendingLogin {
		fresh, err := a.bindIdentity(p)
		if err != nil {
			return protocol.Snapshot{}, err
		}
		return a.restore(rpc, p, fresh, in.Identity)
	}
	return a.restore(rpc, p, id, in.Identity)
}

func (a *Agent) restore(rpc child, p provider.Provider, id, expected string) (protocol.Snapshot, error) {
	if expected != "" && id != expected {
		return protocol.Snapshot{}, errInvalid
	}
	if p.SignedIn && !ids.Valid(id) {
		return protocol.Snapshot{}, errFailed
	}
	a.identity, a.rpc = id, rpc
	if a.verifyIdentity(p) {
		a.current = p
	}
	out, err := a.snapshot(protocol.Result{})
	if err != nil {
		a.rpc = nil
	}
	return out, err
}

func (a *Agent) snapshot(result protocol.Result) (protocol.Snapshot, error) {
	if a.rpc == nil {
		return protocol.Snapshot{}, errInvalid
	}
	a.syncExpiry()
	p := a.current
	models := make([]protocol.Model, 0, len(p.Models))
	for _, m := range p.Models {
		models = append(models, protocol.Model{ID: m.ID, Protocol: m.Protocol, Context: m.Context, Output: m.Output})
	}
	out := protocol.Snapshot{Result: result, Identity: a.identity}
	out.Result.Status = protocol.Status{
		SignedIn: p.SignedIn, Methods: append([]provider.Method{}, p.Methods...), Models: models,
		Options: append([]provider.Option{}, p.Options...), Fallback: p.FellBack,
		Usage: p.Usage, Checkin: p.Checkin, Actions: p.Actions, Renews: p.Renews,
	}
	if a.quota != nil {
		quota := *a.quota
		quota.Actions = slices.Clone(a.quota.Actions)
		quota.Windows = slices.Clone(a.quota.Windows)
		out.Result.Status.Quota = &quota
	}
	if a.cfg.Pairing.Placement == protocol.Managed && !a.mismatch {
		data, err := readFile(a.state, "auth.json", protocol.MaxState)
		if err != nil {
			return protocol.Snapshot{}, errFailed
		}
		out.State = data
	}
	return out, nil
}
