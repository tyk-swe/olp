package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

type Config struct {
	Pairing    protocol.Pairing
	Spec       string
	Options    json.RawMessage
	Sandbox    sandbox.Config
	Container  *Container
	AccountDir string
}

type rpc interface {
	Call(context.Context, string, any, any) error
	Fetch(context.Context, FetchRequest) (*http.Response, error)
	Done() <-chan struct{}
	TakeExpiry() bool
}

type Agent struct {
	lifetime context.Context
	cancel   context.CancelFunc
	gate     chan struct{}
	cfg      Config
	start    func(sandbox.Config) (rpc, func() error, error)
	stop     func() error
	rpc      rpc
	closed   bool
	state    string
	identity string
	mismatch bool
	current  Provider
	login    *login
	quota    *protocol.UsageResult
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
	if p.Placement != protocol.Managed && (cfg.Container != nil || p.Placement != protocol.Paired || cfg.AccountDir == "") {
		return nil, errInvalid
	}
	config := cfg
	config.Options = options
	lifetime, cancel := context.WithCancel(ctx)
	start := func(c sandbox.Config) (rpc, func() error, error) {
		cmd, cleanup, err := cfg.command(lifetime, c)
		if err != nil {
			return nil, nil, err
		}
		h, err := startHost(cmd, p.Provider)
		if err != nil {
			cleanup()
			return nil, nil, err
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

func (c Config) identityScope() string {
	if c.Container != nil {
		return c.Container.RunnerID
	}
	return c.Pairing.Fingerprint
}

func (a *Agent) verifyIdentity(p Provider) bool {
	if a.identity == "" {
		return true
	}
	observed := p.AccountIdentity(a.cfg.identityScope())
	stored, err := uuid.Parse(a.identity)
	if observed == a.identity || observed == "" && err == nil && stored.Version() != 8 {
		return true
	}
	a.mismatch = true
	a.current = Provider{ID: p.ID, Methods: p.Methods}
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
	return a.shutdown()
}

func (a *Agent) shutdown() error {
	a.closed = true
	a.cancel()
	a.login = nil
	a.rpc = nil
	var err error
	if a.stop != nil {
		err = a.stop()
	}
	if a.cfg.Pairing.Placement == protocol.Managed && a.state != "" {
		return errors.Join(err, os.RemoveAll(a.state))
	}
	return err
}

func (a *Agent) Initialize(ctx context.Context, in protocol.Initialize) (protocol.Snapshot, error) {
	if !a.enter(ctx) {
		return protocol.Snapshot{}, errInvalid
	}
	defer a.leave()
	return a.initialize(ctx, in)
}

func (a *Agent) initialize(ctx context.Context, in protocol.Initialize) (out protocol.Snapshot, retErr error) {
	if a.state != "" || in.Pairing != a.cfg.Pairing || len(in.State) > protocol.MaxState {
		return protocol.Snapshot{}, errInvalid
	}
	dir, id, err := a.cfg.prepare(in)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	a.state = dir
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, a.shutdown())
		}
	}()
	cfg := a.cfg.Sandbox
	cfg.State = dir
	rpc, stop, err := a.start(cfg)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	a.stop = stop
	go func() {
		select {
		case <-rpc.Done():
			a.cancel()
		case <-a.lifetime.Done():
		}
	}()
	rows, err := a.cfg.initProviders(ctx, rpc, dir)
	if err != nil {
		return protocol.Snapshot{}, errFailed
	}
	index := slices.IndexFunc(rows, func(p Provider) bool { return p.ID == in.Pairing.Provider })
	if index < 0 || slices.ContainsFunc(rows, func(p Provider) bool { return p.SignedIn && p.ID != in.Pairing.Provider }) {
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

func (a *Agent) restore(rpc rpc, p Provider, id, expected string) (protocol.Snapshot, error) {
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
	return a.snapshot(protocol.Result{})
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
		SignedIn: p.SignedIn, Methods: append([]protocol.Method{}, p.Methods...), Models: models,
		Options: append([]protocol.Option{}, p.Options...), Fallback: p.FellBack,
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

func Inspect(ctx context.Context, cfg sandbox.Config, spec string) ([]string, error) {
	ids, _, err := InspectDetails(ctx, Config{Sandbox: cfg, Spec: spec})
	return ids, err
}

func InspectDetails(ctx context.Context, cfg Config) (ids []string, endpoints []bundles.ProviderEndpoints, retErr error) {
	state, err := cfg.managedState()
	if err != nil {
		return nil, nil, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(state)) }()
	limited, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	inspection := Config{Sandbox: cfg.Sandbox, Spec: cfg.Spec, Options: json.RawMessage("{}")}
	if cfg.Container != nil {
		inspection.Container = &Container{}
	}
	paths := cfg.Sandbox
	paths.State = state
	cmd, cleanup, err := inspection.command(limited, paths)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()
	h, err := launchHost(cmd, "", cfg.Container != nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { retErr = errors.Join(retErr, h.Close()) }()
	rows, err := inspection.initProviders(limited, h, state)
	if err != nil {
		if cfg.Container != nil {
			return nil, nil, errors.New("offline provider inspection failed")
		}
		return nil, nil, errors.New("sandbox inspection failed, check bubblewrap and provider package")
	}
	for _, row := range rows {
		ids = append(ids, row.ID)
		endpoints = append(endpoints, bundles.ProviderEndpoints{API: row.API, ModelURLs: row.modelURLs})
	}
	return ids, endpoints, nil
}
