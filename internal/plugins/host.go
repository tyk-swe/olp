package plugins

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	maxHosted     = 16
	loadTimeout   = 2 * time.Minute
	usableRecheck = 30 * time.Second
)

type Host struct {
	runtime *Runtime
	db      database.Queryer
	mu      sync.Mutex
	hosted  map[string]*hosted
	clock   uint64
}

type hosted struct {
	loaded   chan struct{}
	module   *Module
	manifest abi.Manifest
	err      error
	pins     int
	calls    int
	used     uint64
	verified time.Time
	checking bool
}

func NewHost(runtime *Runtime, db database.Queryer) *Host {
	return &Host{runtime: runtime, db: db, hosted: map[string]*hosted{}}
}

func (h *Host) Sign(ctx context.Context, digest string, request abi.SignRequest, secrets []string) (abi.SignResult, error) {
	var result abi.SignResult
	err := h.invoke(ctx, digest, nil, Call{Method: abi.MethodSign, Params: request, Secrets: secrets}, &result)
	return result, err
}

func (h *Host) RoutePredicate(ctx context.Context, digest string, input abi.RoutePredicate) (bool, error) {
	var verdict abi.RouteVerdict
	check := func(m abi.Manifest) error {
		if !m.Capabilities.RoutePredicate {
			return refuse(CodeFailed, "The plugin does not declare route_predicate capability.")
		}
		return nil
	}
	err := h.invoke(ctx, digest, check, Call{Method: abi.MethodRoutePredicate, Params: input}, &verdict)
	return verdict.Match, err
}

func (h *Host) PinGuardrail(ctx context.Context, digest string) (func(), error) {
	entry := h.use(digest)
	_, manifest, err := entry.wait(ctx)
	if err != nil {
		h.done(entry)
		return nil, errors.New("guardrail plugin could not be loaded")
	}
	if !manifest.Capabilities.Guardrail {
		h.done(entry)
		return nil, errors.New("approved guardrail plugin required")
	}
	h.mu.Lock()
	entry.pins++
	entry.calls--
	h.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			entry.pins--
			evicted := h.evictExcess()
			h.mu.Unlock()
			closeModules(context.Background(), evicted)
		})
	}, nil
}

func (h *Host) Guardrail(ctx context.Context, digest string, input abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
	var verdict abi.GuardrailVerdict
	check := func(m abi.Manifest) error {
		if !m.Capabilities.Guardrail {
			return refuse(CodeFailed, "The plugin does not declare guardrail capability.")
		}
		return nil
	}
	err := h.invoke(ctx, digest, check, Call{Method: abi.MethodGuardrail, Params: input, SuppressDiagnostics: true}, &verdict)
	if err != nil {
		return abi.GuardrailVerdict{}, errors.New("guardrail plugin evaluation failed")
	}
	return verdict, nil
}

func (h *Host) Manifest(ctx context.Context, digest string) (abi.Manifest, error) {
	h.mu.Lock()
	entry := h.hosted[digest]
	if entry != nil && entry.module != nil {
		manifest := entry.manifest
		if !entry.checking && time.Since(entry.verified) >= usableRecheck {
			entry.checking = true
			go h.recheck(digest, entry)
		}
		h.mu.Unlock()
		return manifest, nil
	}
	h.mu.Unlock()
	installed, err := usable(ctx, h.db, digest, false)
	return installed.Manifest, err
}

func (h *Host) RefreshGrant(ctx context.Context, digest string, refresh abi.GrantRefresh, client *http.Client, secrets []string) (abi.Grant, error) {
	var grant abi.Grant
	manifest, err := h.Manifest(ctx, digest)
	if err != nil {
		return grant, notSent(err)
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	err = h.invoke(ctx, digest, nil, Call{Method: abi.MethodGrantRefresh, Params: refresh, Secrets: secrets, HTTP: &HTTP{Origins: manifest.Origins, Client: client}}, &grant)
	if err != nil && !connected.Load() {
		err = notSent(err)
	}
	return grant, err
}

func (h *Host) Call(ctx context.Context, digest string, call Call, result any) error {
	return h.invoke(ctx, digest, nil, call, result)
}

func (h *Host) invoke(ctx context.Context, digest string, check func(abi.Manifest) error, call Call, result any) error {
	call.out = call.output(h.runtime.log, digest)
	entry := h.use(digest)
	defer h.done(entry)
	mod, manifest, err := entry.wait(ctx)
	if err == nil && check != nil {
		err = check(manifest)
	}
	if err == nil {
		err = mod.Call(ctx, call, result)
	}
	h.failed(ctx, call.out, call.Method, err)
	return err
}

func (h *Host) Prepare(digest string) { h.done(h.use(digest)) }

func (h *Host) PreparePinned(ctx context.Context) error {
	digests, err := pinnedDigests(ctx, h.db, maxHosted)
	if err != nil {
		return err
	}
	for _, digest := range digests {
		entry := h.use(digest)
		_, _, err := entry.wait(ctx)
		h.done(entry)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			h.runtime.log.Warn("plugin could not be prepared", "plugin_digest", digest, "error", err)
		}
	}
	return nil
}

func (h *Host) failed(ctx context.Context, out *output, method string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	if reported, ok := errors.AsType[*abi.Error](err); ok && method == abi.MethodGrantPoll &&
		(reported.Code == abi.CodeAuthorizationPending || reported.Code == abi.CodeSlowDown) {
		return
	}
	out.record(abi.LogRecord{Level: "warn", Message: "plugin call failed", Attrs: map[string]string{"error": err.Error()}})
}

func (h *Host) Evict(digest string) {
	h.mu.Lock()
	entry := h.hosted[digest]
	delete(h.hosted, digest)
	h.mu.Unlock()
	if entry != nil {
		entry.closeLoaded(context.Background())
	}
}

func (h *Host) Close(ctx context.Context) {
	h.mu.Lock()
	entries := h.hosted
	h.hosted = map[string]*hosted{}
	h.mu.Unlock()
	for _, entry := range entries {
		entry.closeLoaded(ctx)
	}
}

func (entry *hosted) wait(ctx context.Context) (*Module, abi.Manifest, error) {
	select {
	case <-entry.loaded:
		return entry.module, entry.manifest, entry.err
	case <-ctx.Done():
		return nil, abi.Manifest{}, ctx.Err()
	}
}

func (entry *hosted) closeLoaded(ctx context.Context) {
	select {
	case <-entry.loaded:
		if entry.module != nil {
			_ = entry.module.Close(ctx)
		}
	default:
	}
}

func (h *Host) use(digest string) *hosted {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.hosted[digest]
	if entry == nil {
		entry = &hosted{loaded: make(chan struct{})}
		h.hosted[digest] = entry
		go h.load(digest, entry)
	} else if entry.module != nil && !entry.checking && time.Since(entry.verified) >= usableRecheck {
		entry.checking = true
		go h.recheck(digest, entry)
	}
	h.clock++
	entry.calls, entry.used = entry.calls+1, h.clock
	return entry
}

func (h *Host) done(entry *hosted) {
	h.mu.Lock()
	entry.calls--
	var evicted []*Module
	if entry.calls == 0 && entry.pins == 0 {
		evicted = h.evictExcess()
	}
	h.mu.Unlock()
	closeModules(context.Background(), evicted)
}

func (h *Host) load(digest string, entry *hosted) {
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	defer cancel()
	var loaded *Module
	installed, err := Usable(ctx, h.db, digest)
	if err == nil {
		loaded, err = h.runtime.Load(ctx, installed.Module)
	}
	h.mu.Lock()
	entry.err = err
	var evicted []*Module
	switch {
	case err != nil:
		if h.hosted[digest] == entry {
			delete(h.hosted, digest)
		}
	case h.hosted[digest] != entry:
		entry.err = refuse(CodeNotInstalled, "The plugin is no longer installed.")
		evicted = append(evicted, loaded)
	default:
		entry.module = loaded
		entry.manifest = installed.Manifest
		entry.verified = time.Now()
		evicted = h.evictExcess()
	}
	close(entry.loaded)
	h.mu.Unlock()
	closeModules(ctx, evicted)
}

func (h *Host) recheck(digest string, entry *hosted) {
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	defer cancel()
	_, err := usable(ctx, h.db, digest, false)
	h.mu.Lock()
	entry.checking = false
	_, refused := errors.AsType[*problem.Problem](err)
	stopped := false
	switch {
	case !refused:
		entry.verified = time.Now()
	case h.hosted[digest] == entry:
		delete(h.hosted, digest)
		stopped = true
	}
	h.mu.Unlock()
	if stopped {
		h.runtime.log.Warn("cached plugin stopped: it is no longer usable", "plugin_digest", digest, "error", err)
		_ = entry.module.Close(ctx)
	}
}

func (h *Host) evictExcess() []*Module {
	unpinned := 0
	for _, entry := range h.hosted {
		if entry.pins == 0 {
			unpinned++
		}
	}
	var evicted []*Module
	for unpinned > maxHosted {
		var oldest *hosted
		var digest string
		for d, entry := range h.hosted {
			if entry.module != nil && entry.pins == 0 && entry.calls == 0 && (oldest == nil || entry.used < oldest.used) {
				oldest, digest = entry, d
			}
		}
		if oldest == nil {
			break
		}
		delete(h.hosted, digest)
		unpinned--
		evicted = append(evicted, oldest.module)
	}
	return evicted
}

func closeModules(ctx context.Context, modules []*Module) {
	for _, m := range modules {
		_ = m.Close(ctx)
	}
}
