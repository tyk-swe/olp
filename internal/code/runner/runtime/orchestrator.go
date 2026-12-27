package runtime

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"golang.org/x/sync/singleflight"
)

type Config struct {
	MaxContainers                             int
	ServerURL, EgressProxyURL, InstallationID string
	IdleTimeout, WakeTimeout                  time.Duration
	MaxBundleBytes                            int
}

type RuntimeInfo struct {
	Kind             string
	Enabled, Healthy bool
	IdleTimeout      time.Duration
	MaxBundleBytes   int
}

type Orchestrator struct {
	OnStageInvalidate func(string)
	driver            Driver
	pool              *pgxpool.Pool
	runners           runnerStore
	bundles           bundles.Store
	coord             *coordination.Client
	config            Config
	log               *slog.Logger
	wakes             singleflight.Group
	capacity          sync.Mutex
	pending           int
	mu                sync.Mutex
	subscribers       map[string]map[chan string]struct{}
}

func NewOrchestrator(driver Driver, pool *pgxpool.Pool, store bundles.Store, coord *coordination.Client, c Config, log *slog.Logger) *Orchestrator {
	cfg := Config{
		MaxContainers:  c.MaxContainers,
		ServerURL:      strings.TrimRight(c.ServerURL, "/"),
		EgressProxyURL: c.EgressProxyURL,
		InstallationID: c.InstallationID,
		IdleTimeout:    c.IdleTimeout,
		WakeTimeout:    cmp.Or(c.WakeTimeout, time.Minute),
		MaxBundleBytes: min(cmp.Or(c.MaxBundleBytes, bundles.MaxCompressed), bundles.MaxCompressed),
	}
	return &Orchestrator{
		driver: driver, pool: pool, runners: postgres{pool}, bundles: store,
		coord: coord, config: cfg, log: cmp.Or(log, slog.Default()),
		subscribers: make(map[string]map[chan string]struct{}),
	}
}

func (o *Orchestrator) RuntimeInfo(ctx context.Context) RuntimeInfo {
	if o.driver == nil {
		return RuntimeInfo{IdleTimeout: o.config.IdleTimeout, MaxBundleBytes: o.config.MaxBundleBytes}
	}
	return RuntimeInfo{o.driver.Kind(), true, o.driver.Health(ctx) == nil, o.config.IdleTimeout, o.config.MaxBundleBytes}
}

func Token() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (o *Orchestrator) proxy(role, secret string) (string, error) {
	if o.config.EgressProxyURL == "" {
		return "", nil
	}
	u, err := url.Parse(o.config.EgressProxyURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("invalid egress proxy URL")
	}
	u.User = url.UserPassword(role, secret)
	return u.String(), nil
}

func redact(s string) string {
	clean := protocol.RedactLog(s[:min(len(s), logLimit)])
	return strings.ToValidUTF8(strings.ReplaceAll(clean[:min(len(clean), logLimit)], "\x00", ""), "")
}

func (o *Orchestrator) Logs(ctx context.Context, id string, tail int) (Logs, error) {
	if o.driver == nil {
		return Logs{}, ErrDisabled
	}
	r, err := o.runners.load(ctx, id)
	if err != nil {
		return Logs{}, err
	}
	if r.ref == "" {
		return Logs{}, ErrNotFound
	}
	return o.logs(ctx, r.ref, tail)
}

func (o *Orchestrator) logs(ctx context.Context, ref ContainerRef, tail int) (Logs, error) {
	l, err := o.driver.Logs(ctx, ref, tailLines(tail))
	if err != nil {
		return Logs{}, err
	}
	out := redact(l.Stdout)
	stderr := redact(l.Stderr)
	n := min(len(stderr), logLimit-len(out))
	return Logs{Stdout: out, Stderr: strings.ToValidUTF8(stderr[:n], ""), Truncated: l.Truncated || len(l.Stdout)+len(l.Stderr) > logLimit || n < len(stderr)}, nil
}

var ErrDisabled = problem.Fail(503, "runtime_disabled", "Managed containers are disabled.")
var errBusy = problem.Fail(409, "runner_busy", "The runner is changing state.")
var errContainerLimit = problem.Fail(409, "container_limit", "Stop an unused container before starting another.")

const reserveCapacityScript = `
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
local pending = redis.call('ZCARD', KEYS[1])
if tonumber(ARGV[1]) + pending >= tonumber(ARGV[2]) then
	return 0
end
local ttl = tonumber(ARGV[4])
redis.call('ZADD', KEYS[1], now + ttl, ARGV[3])
if redis.call('PTTL', KEYS[1]) < ttl then
	redis.call('PEXPIRE', KEYS[1], ttl)
end
return 1
`

func (o *Orchestrator) key(id string) string {
	return coordination.Namespace(o.config.InstallationID) + "runner:" + id
}

func (o *Orchestrator) lock(ctx context.Context, id string) (func(), error) {
	if o.coord == nil {
		return func() {}, nil
	}
	key, owner := o.key(id)+":lock", Token()
	ttl := strconv.Itoa(int(o.config.WakeTimeout/time.Second) + 10)
	result, err := o.coord.Do(ctx, "SET", key, owner, "NX", "EX", ttl)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errBusy
	}
	return func() {
		_, err := o.coord.Do(context.WithoutCancel(ctx), "EVAL", `if redis.call("get",KEYS[1])==ARGV[1] then return redis.call("del",KEYS[1]) end return 0`, "1", key, owner)
		if err != nil {
			o.log.Warn("runner unlock failed", "error", err)
		}
	}, nil
}

func (o *Orchestrator) SubscribeEvents(ctx context.Context, id string) <-chan string {
	ch := make(chan string, 32)
	o.mu.Lock()
	if o.subscribers[id] == nil {
		o.subscribers[id] = make(map[chan string]struct{})
	}
	o.subscribers[id][ch] = struct{}{}
	o.mu.Unlock()
	var release func()
	if o.coord != nil {
		_, closeSub, err := o.coord.Subscribe(ctx, o.key(id), func(event string) {
			o.mu.Lock()
			defer o.mu.Unlock()
			if _, open := o.subscribers[id][ch]; open {
				deliver(ch, event)
			}
		})
		if err != nil {
			o.log.Warn("runner subscription failed", "error", err)
		} else {
			release = closeSub
		}
	}
	context.AfterFunc(ctx, func() {
		if release != nil {
			release()
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.subscribers[id], ch)
		if len(o.subscribers[id]) == 0 {
			delete(o.subscribers, id)
		}
		close(ch)
	})
	return ch
}

func deliver(ch chan string, event string) {
	select {
	case ch <- event:
	default:
	}
}

func (o *Orchestrator) NotifyEvent(id, event string) {
	if o.coord != nil {
		_, err := o.coord.Do(context.Background(), "PUBLISH", o.key(id), event)
		if err == nil {
			return
		}
		o.log.Warn("runner notification failed", "error", err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for ch := range o.subscribers[id] {
		deliver(ch, event)
	}
}

func (o *Orchestrator) NotifyReady(id string)        { o.NotifyEvent(id, "ready") }
func (o *Orchestrator) NotifyDisconnected(id string) { o.NotifyEvent(id, "disconnected") }
func (o *Orchestrator) Enabled() bool                { return o != nil && o.driver != nil }

func (o *Orchestrator) NotifyBlocked(_ context.Context, id string, event protocol.BlockedOriginEvent) {
	data, err := json.Marshal(event)
	if err == nil {
		o.NotifyEvent(id, "blocked_origin:"+string(data))
	}
}

func (o *Orchestrator) capacityTTL() time.Duration {
	if o.config.WakeTimeout > 0 {
		return o.config.WakeTimeout
	}
	return time.Minute
}

func (o *Orchestrator) reserveCapacity(ctx context.Context, live int) (func(), error) {
	if o.coord == nil {
		o.capacity.Lock()
		if live+o.pending >= o.config.MaxContainers {
			o.capacity.Unlock()
			return nil, errContainerLimit
		}
		o.pending++
		o.capacity.Unlock()
		return func() {
			o.capacity.Lock()
			o.pending--
			o.capacity.Unlock()
		}, nil
	}
	key, token := o.key("capacity")+":pending", Token()
	ttlMs := max(o.capacityTTL().Milliseconds(), 1)
	result, err := o.coord.Do(ctx, "EVAL", reserveCapacityScript, "1", key,
		strconv.Itoa(live),
		strconv.Itoa(o.config.MaxContainers),
		token,
		strconv.FormatInt(ttlMs, 10),
	)
	if err != nil {
		return nil, err
	}
	if result != int64(1) {
		return nil, errContainerLimit
	}
	return func() {
		if _, err := o.coord.Do(context.WithoutCancel(ctx), "ZREM", key, token); err != nil {
			o.log.Warn("capacity slot release failed", "error", err)
		}
	}, nil
}

func (o *Orchestrator) startContainer(ctx context.Context, start func() (ContainerRef, error)) (ContainerRef, error) {
	if o.config.MaxContainers <= 0 {
		return start()
	}
	refs, err := o.driver.ListManaged(ctx)
	if err != nil {
		return "", err
	}
	release, err := o.reserveCapacity(ctx, len(refs))
	if err != nil {
		return "", err
	}
	defer release()
	return start()
}
