package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/coordination"
)

type fakeDriver struct {
	health        error
	start         func(RunnerSpec)
	list          func(context.Context) ([]ContainerRef, error)
	stage         StageSpec
	starts, stops atomic.Int32
	state         ContainerState
	logs          Logs
}

func (d *fakeDriver) Kind() string                 { return "fake" }
func (d *fakeDriver) Health(context.Context) error { return d.health }
func (d *fakeDriver) RunStage(_ context.Context, s StageSpec) (ContainerRef, error) {
	d.stage = s
	return "stage", nil
}

func (d *fakeDriver) StartRunner(_ context.Context, s RunnerSpec) (ContainerRef, error) {
	n := d.starts.Add(1)
	if d.start != nil {
		d.start(s)
	}
	return ContainerRef(fmt.Sprintf("runner-%d", n)), nil
}

func (d *fakeDriver) Stop(context.Context, ContainerRef) error { d.stops.Add(1); return nil }
func (d *fakeDriver) Inspect(context.Context, ContainerRef) (ContainerState, error) {
	return d.state, nil
}

func (d *fakeDriver) Logs(context.Context, ContainerRef, int) (Logs, error) { return d.logs, nil }
func (d *fakeDriver) ListManaged(ctx context.Context) ([]ContainerRef, error) {
	if d.list != nil {
		return d.list(ctx)
	}
	return []ContainerRef{"orphan"}, nil
}

type memoryRunners struct {
	mu      sync.Mutex
	current runner
	detail  string
}

func (m *memoryRunners) load(context.Context, string) (runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current, nil
}

func (m *memoryRunners) update(_ context.Context, r runner, t transition) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current.fingerprint != r.fingerprint || m.current.ref != r.ref || m.current.state != r.state {
		return errBusy
	}
	m.current.ref = t.ref
	m.current.fingerprint = t.fingerprint
	m.current.state = t.state
	m.current.desired = t.desired
	m.current.online = t.state == protocol.RuntimeRunning
	m.detail = t.detail
	return nil
}

func fixture(d *fakeDriver, timeout time.Duration) (*Orchestrator, *memoryRunners) {
	o := NewOrchestrator(d, nil, nil, nil, Config{IdleTimeout: time.Minute, WakeTimeout: timeout, EgressProxyURL: "http://proxy:8080"}, nil)
	m := &memoryRunners{current: runner{id: "x", authorized: true, bundle: "bundle", desired: protocol.DesiredSleeping, state: protocol.RuntimeSleeping}}
	o.runners = m
	return o, m
}

func TestWakeAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := &fakeDriver{}
	o, m := fixture(d, 3*time.Second)
	d.start = func(s RunnerSpec) {
		r, _ := m.load(ctx, s.RunnerID)
		if r.state != protocol.RuntimeStarting || len(s.Token) != 64 || r.fingerprint != protocol.Digest([]byte(s.Token)) || s.ProxyURL != "http://runner:"+s.Token+"@proxy:8080" {
			t.Error("invalid runner start")
		}
		o.NotifyReady(s.RunnerID)
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if err := o.EnsureOnline(ctx, "x"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	before, _ := m.load(ctx, "x")
	if d.starts.Load() != 1 || before.state != protocol.RuntimeRunning || before.desired != protocol.DesiredRunning || before.ref == "" {
		t.Fatal("wake did not converge")
	}
	if err := o.Restart(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	after, _ := m.load(ctx, "x")
	if after.fingerprint == before.fingerprint || after.ref == before.ref || d.stops.Load() != 1 {
		t.Fatal("restart did not replace runner and credentials")
	}
	if err := o.Stop(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if err := o.EnsureOnline(ctx, "x"); err == nil || d.starts.Load() != 2 {
		t.Fatal("woke manually stopped runner")
	}
	if err := o.Start(ctx, "x"); err != nil || d.starts.Load() != 3 {
		t.Fatal(err)
	}
}

func TestWakeTimeout(t *testing.T) {
	t.Parallel()
	d := &fakeDriver{logs: Logs{Stderr: "startup failed\nAuthorization: Bearer hidden"}}
	o, m := fixture(d, 30*time.Millisecond)
	if err := o.EnsureOnline(t.Context(), "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if d.stops.Load() != 1 || m.current.ref != "" || m.current.state != protocol.RuntimeError || strings.Contains(m.detail, "hidden") || !strings.Contains(m.detail, "startup failed") {
		t.Fatal("missing cleanup or unsafe error")
	}
}

func TestReconcileIdleAndCrash(t *testing.T) {
	t.Parallel()
	d := &fakeDriver{state: ContainerState{State: "running"}, logs: Logs{Stderr: "panic\npassword=private"}}
	o, m := fixture(d, time.Second)
	d.start = func(s RunnerSpec) { o.NotifyReady(s.RunnerID) }
	ctx := t.Context()
	if err := o.Start(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	c := reconciler{o, make(map[string]retry)}
	if err := c.checkRunner(ctx, m.current); err != nil || m.current.state != protocol.RuntimeSleeping || m.current.ref != "" {
		t.Fatal("did not hibernate", err)
	}
	if err := o.EnsureOnline(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	d.state = ContainerState{"exited", 19}
	for range maxRetries + 2 {
		if err := c.checkRunner(ctx, m.current); err != nil {
			t.Fatal(err)
		}
	}
	if d.starts.Load() != 2+maxRetries || m.current.state != protocol.RuntimeError || !strings.Contains(m.detail, "19") || !strings.Contains(m.detail, "panic") || strings.Contains(m.detail, "private") {
		t.Fatal("unbounded retries or lost diagnostic")
	}
}

func TestRuntimeInfoLogsAndEvents(t *testing.T) {
	t.Parallel()
	d := &fakeDriver{health: errors.New("unavailable"), logs: Logs{Stdout: "api_key=private\n" + Token() + "\n" + strings.Repeat("x", logLimit), Stderr: "password=private"}}
	o, m := fixture(d, time.Second)
	m.current.ref = "x"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if info := o.RuntimeInfo(ctx); info.Healthy || !info.Enabled || info.Kind != "fake" || info.IdleTimeout != time.Minute || info.MaxBundleBytes != bundles.MaxCompressed {
		t.Fatal(info)
	}
	l, err := o.Logs(ctx, "x", 100)
	if err != nil || !l.Truncated || len(l.Stdout)+len(l.Stderr) > logLimit || !strings.HasPrefix(l.Stdout, "[REDACTED]\n[REDACTED]") {
		t.Fatal("unbounded or unredacted logs", err)
	}
	a, b := o.SubscribeEvents(ctx, "x"), o.SubscribeEvents(ctx, "x")
	o.NotifyReady("other")
	o.NotifyEvent("x", "activity")
	o.NotifyDisconnected("x")
	for _, ch := range []<-chan string{a, b} {
		for _, want := range []string{"activity", "disconnected"} {
			select {
			case got := <-ch:
				if got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			default:
				t.Fatal("missing event", want)
			}
		}
	}
	cancel()
	if _, ok := <-a; ok {
		t.Fatal("subscription still open")
	}
}

type memoryBundles struct {
	bundles.Store
	puts int
}

func (s *memoryBundles) Put(_ context.Context, data []byte) (string, error) {
	s.puts++
	return protocol.Digest(data), nil
}

func staged(t *testing.T) StagePayload {
	t.Helper()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "package.json"), []byte(`{"name":"example"}`), 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "snapshot")
	b, err := bundle.Stage(t.Context(), dest, src, false)
	if err != nil {
		t.Fatal(err)
	}
	m := protocol.Manifest{Name: b.Name, Source: b.Source, PackageDigest: b.Digest, RuntimeDigest: protocol.Digest(nil), Providers: []string{"test"}, Permissions: protocol.Permissions{Origins: []string{}, Files: []string{}, Executables: []string{}}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	archive, _, err := bundles.Pack(t.Context(), dest)
	if err != nil {
		t.Fatal(err)
	}
	return StagePayload{Manifest: &m, Bundle: archive}
}

func TestStageVerification(t *testing.T) {
	ctx := t.Context()
	p := staged(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	store := &memoryBundles{}
	o := NewOrchestrator(&fakeDriver{}, nil, store, nil, Config{}, nil)
	if digest, err := o.storeStage(ctx, p, false); err != nil || digest != protocol.Digest(p.Bundle) {
		t.Fatal(digest, err)
	}
	if _, err := o.storeStage(ctx, StagePayload{Manifest: p.Manifest, Bundle: []byte("invalid")}, false); err == nil {
		t.Fatal("accepted invalid archive")
	}
	p.Manifest.Providers = []string{"different"}
	if _, err := o.storeStage(ctx, p, false); err == nil || store.puts != 1 {
		t.Fatal("stored mismatched manifest")
	}
}

func TestStageSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := &memoryBundles{}
	o := NewOrchestrator(&fakeDriver{}, nil, store, nil, Config{MaxBundleBytes: 16, ServerURL: "https://example.org/"}, nil)
	if _, err := o.PrepareStage(ctx, protocol.StageInput{Source: "/tmp/package"}, nil); err == nil {
		t.Fatal("accepted a local path")
	}
	if _, err := o.PrepareStage(ctx, protocol.StageInput{}, make([]byte, 17)); err == nil {
		t.Fatal("accepted oversized upload")
	}
	archive := []byte("upload")
	job, err := o.PrepareStage(ctx, protocol.StageInput{}, archive)
	if err != nil || job.Input.Source != "upload" || job.UploadURL != "https://example.org/code-runners/v1/stage-jobs/"+job.JobID+"/upload" || job.digest != protocol.Digest(archive) || store.puts != 1 {
		t.Fatal("invalid prepared upload", err)
	}
}

type fakeValkey struct {
	listener net.Listener
	mu       sync.Mutex
	zsets    map[string]map[string]int64
	locks    map[string]string
}

func startFakeValkey(t *testing.T) *fakeValkey {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeValkey{
		listener: ln,
		zsets:    make(map[string]map[string]int64),
		locks:    make(map[string]string),
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *fakeValkey) client(t *testing.T) *coordination.Client {
	t.Helper()
	cfg, err := coordination.Configuration("redis://"+s.listener.Addr().String(), "", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := coordination.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func (s *fakeValkey) leakReservation(key, token string, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.zsets[key] == nil {
		s.zsets[key] = make(map[string]int64)
	}
	s.zsets[key][token] = time.Now().Add(ttl).UnixMilli()
}

func (s *fakeValkey) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	for {
		args, err := readRESPArray(r)
		if err != nil {
			return
		}
		resp := s.handle(args)
		if _, err := io.WriteString(conn, resp); err != nil {
			return
		}
	}
}

func readRESPArray(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	count, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "*")))
	if err != nil {
		return nil, err
	}
	args := make([]string, count)
	for i := range count {
		lenLine, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(lenLine, "$")))
		if err != nil || n < 0 {
			return nil, errors.New("invalid bulk string")
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:n])
	}
	return args, nil
}

func (s *fakeValkey) handle(args []string) string {
	if len(args) == 0 {
		return "-ERR empty command\r\n"
	}
	switch strings.ToUpper(args[0]) {
	case "HELLO":
		return "%1\r\n+proto\r\n:3\r\n"
	case "PING":
		return "+PONG\r\n"
	case "SET":
		// Support SET key val NX ... so restoring o.lock(ctx, "capacity") fails tests with runner_busy.
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(args) >= 4 && strings.EqualFold(args[3], "NX") {
			if _, exists := s.locks[args[1]]; exists {
				return "_\r\n"
			}
			s.locks[args[1]] = args[2]
		}
		return "+OK\r\n"
	case "EVAL":
		if len(args) < 8 || args[1] != reserveCapacityScript || args[2] != "1" {
			return "-ERR unexpected EVAL\r\n"
		}
		key := args[3]
		live, err1 := strconv.Atoi(args[4])
		maxContainers, err2 := strconv.Atoi(args[5])
		token := args[6]
		ttlMs, err3 := strconv.ParseInt(args[7], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "-ERR invalid EVAL args\r\n"
		}
		now := time.Now().UnixMilli()
		s.mu.Lock()
		defer s.mu.Unlock()
		zset := s.zsets[key]
		for m, exp := range zset {
			if exp <= now {
				delete(zset, m)
			}
		}
		if live+len(zset) >= maxContainers {
			return ":0\r\n"
		}
		if zset == nil {
			zset = make(map[string]int64)
			s.zsets[key] = zset
		}
		zset[token] = now + ttlMs
		return ":1\r\n"
	case "ZREM":
		if len(args) < 3 {
			return "-ERR ZREM args\r\n"
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if zset := s.zsets[args[1]]; zset != nil {
			if _, ok := zset[args[2]]; ok {
				delete(zset, args[2])
				return ":1\r\n"
			}
		}
		return ":0\r\n"
	default:
		return "+OK\r\n"
	}
}

func assertProblem(t *testing.T, err error, wantStatus int, wantCode string) {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("got error %v, want problem %d %s", err, wantStatus, wantCode)
	}
	if p.Status != wantStatus || p.Code != wantCode {
		t.Fatalf("got problem %d %q, want %d %q", p.Status, p.Code, wantStatus, wantCode)
	}
}

func TestStartContainerConcurrentOverlap(t *testing.T) {
	t.Parallel()
	const slots = 4
	for _, distributed := range []bool{false, true} {
		name := "in_process"
		if distributed {
			name = "valkey_multi_replica"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &fakeDriver{list: func(context.Context) ([]ContainerRef, error) { return nil, nil }}
			cfg := Config{MaxContainers: slots, WakeTimeout: 2 * time.Second, InstallationID: "overlap-" + name}
			replicas := make([]*Orchestrator, slots)
			if distributed {
				vk := startFakeValkey(t)
				for i := range replicas {
					replicas[i] = NewOrchestrator(d, nil, nil, vk.client(t), cfg, nil)
				}
			} else {
				o := NewOrchestrator(d, nil, nil, nil, cfg, nil)
				for i := range replicas {
					replicas[i] = o
				}
			}

			var active, peak atomic.Int32
			entered := make(chan struct{}, slots)
			release := make(chan struct{})
			errs := make(chan error, slots)

			var wg sync.WaitGroup
			for i := range slots {
				orch := replicas[i]
				wg.Go(func() {
					_, err := orch.startContainer(t.Context(), func() (ContainerRef, error) {
						cur := active.Add(1)
						for {
							prev := peak.Load()
							if cur <= prev || peak.CompareAndSwap(prev, cur) {
								break
							}
						}
						entered <- struct{}{}
						<-release
						active.Add(-1)
						return ContainerRef(fmt.Sprintf("c-%d", i)), nil
					})
					errs <- err
				})
			}

			deadline := time.After(2 * time.Second)
			for range slots {
				select {
				case <-entered:
				case err := <-errs:
					close(release)
					wg.Wait()
					t.Fatalf("startContainer failed before all %d starts overlapped: %v", slots, err)
				case <-deadline:
					close(release)
					wg.Wait()
					t.Fatalf("startContainer serialized starts: only %d/%d entered concurrently", peak.Load(), slots)
				}
			}
			close(release)
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatalf("unexpected startContainer error: %v", err)
				}
			}
			if peak.Load() != slots {
				t.Fatalf("peak concurrent starts = %d, want %d", peak.Load(), slots)
			}
		})
	}
}

func TestStartContainerEnforcesMaxContainers(t *testing.T) {
	t.Parallel()
	const (
		maxContainers = 3
		liveCount     = 1
		freeSlots     = maxContainers - liveCount
		totalRequests = 6
	)
	for _, distributed := range []bool{false, true} {
		name := "in_process"
		if distributed {
			name = "valkey_multi_replica"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &fakeDriver{list: func(context.Context) ([]ContainerRef, error) {
				return []ContainerRef{"live-1"}, nil
			}}
			cfg := Config{MaxContainers: maxContainers, WakeTimeout: 2 * time.Second, InstallationID: "limit-" + name}
			var replicas [2]*Orchestrator
			if distributed {
				vk := startFakeValkey(t)
				replicas[0] = NewOrchestrator(d, nil, nil, vk.client(t), cfg, nil)
				replicas[1] = NewOrchestrator(d, nil, nil, vk.client(t), cfg, nil)
			} else {
				o := NewOrchestrator(d, nil, nil, nil, cfg, nil)
				replicas[0], replicas[1] = o, o
			}

			var active, peak atomic.Int32
			admitted := make(chan struct{}, totalRequests)
			rejected := make(chan error, totalRequests)
			release := make(chan struct{})

			var wg sync.WaitGroup
			for i := range totalRequests {
				orch := replicas[i%len(replicas)]
				wg.Go(func() {
					_, err := orch.startContainer(t.Context(), func() (ContainerRef, error) {
						cur := active.Add(1)
						for {
							prev := peak.Load()
							if cur <= prev || peak.CompareAndSwap(prev, cur) {
								break
							}
						}
						admitted <- struct{}{}
						<-release
						active.Add(-1)
						return ContainerRef(fmt.Sprintf("c-%d", i)), nil
					})
					if err != nil {
						rejected <- err
					}
				})
			}

			deadline := time.After(2 * time.Second)
			for range freeSlots {
				select {
				case <-admitted:
				case <-deadline:
					close(release)
					wg.Wait()
					t.Fatalf("timed out waiting for %d admitted starts", freeSlots)
				}
			}
			for range totalRequests - freeSlots {
				select {
				case err := <-rejected:
					assertProblem(t, err, 409, "container_limit")
				case <-deadline:
					close(release)
					wg.Wait()
					t.Fatal("timed out waiting for container_limit rejections")
				}
			}
			close(release)
			wg.Wait()
			if peak.Load() != freeSlots {
				t.Fatalf("peak concurrent starts = %d, want %d", peak.Load(), freeSlots)
			}
		})
	}
}

func TestStartContainerReleasesSlotOnErrorPanicAndCancel(t *testing.T) {
	t.Parallel()
	for _, distributed := range []bool{false, true} {
		name := "in_process"
		if distributed {
			name = "valkey"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &fakeDriver{list: func(context.Context) ([]ContainerRef, error) { return nil, nil }}
			cfg := Config{MaxContainers: 1, WakeTimeout: 2 * time.Second, InstallationID: "release-" + name}
			var coord *coordination.Client
			if distributed {
				coord = startFakeValkey(t).client(t)
			}
			o := NewOrchestrator(d, nil, nil, coord, cfg, nil)

			boom := errors.New("start failed")
			if _, err := o.startContainer(t.Context(), func() (ContainerRef, error) {
				return "", boom
			}); !errors.Is(err, boom) {
				t.Fatalf("got %v, want %v", err, boom)
			}
			if ref, err := o.startContainer(t.Context(), func() (ContainerRef, error) {
				return "ok-after-error", nil
			}); err != nil || ref != "ok-after-error" {
				t.Fatalf("slot not released after error: ref=%q err=%v", ref, err)
			}

			func() {
				defer func() {
					if r := recover(); r == nil {
						t.Fatal("expected panic")
					}
				}()
				_, _ = o.startContainer(t.Context(), func() (ContainerRef, error) {
					panic("driver panic")
				})
			}()
			if ref, err := o.startContainer(t.Context(), func() (ContainerRef, error) {
				return "ok-after-panic", nil
			}); err != nil || ref != "ok-after-panic" {
				t.Fatalf("slot not released after panic: ref=%q err=%v", ref, err)
			}

			cancelCtx, cancel := context.WithCancel(t.Context())
			if _, err := o.startContainer(cancelCtx, func() (ContainerRef, error) {
				cancel()
				return "", context.Canceled
			}); !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want context.Canceled", err)
			}
			if ref, err := o.startContainer(t.Context(), func() (ContainerRef, error) {
				return "ok-after-cancel", nil
			}); err != nil || ref != "ok-after-cancel" {
				t.Fatalf("slot not released after canceled context: ref=%q err=%v", ref, err)
			}
		})
	}
}

func TestStartContainerPrunesExpiredValkeyReservation(t *testing.T) {
	t.Parallel()
	vk := startFakeValkey(t)
	d := &fakeDriver{list: func(context.Context) ([]ContainerRef, error) { return nil, nil }}
	cfg := Config{MaxContainers: 1, WakeTimeout: 40 * time.Millisecond, InstallationID: "expire"}
	o := NewOrchestrator(d, nil, nil, vk.client(t), cfg, nil)

	vk.leakReservation(o.key("capacity")+":pending", "crashed-replica-token", 40*time.Millisecond)

	if _, err := o.startContainer(t.Context(), func() (ContainerRef, error) {
		return "should-not-start", nil
	}); err == nil {
		t.Fatal("expected container_limit while crashed replica token is unexpired")
	} else {
		assertProblem(t, err, 409, "container_limit")
	}

	time.Sleep(60 * time.Millisecond)

	if ref, err := o.startContainer(t.Context(), func() (ContainerRef, error) {
		return "admitted-after-expiry", nil
	}); err != nil || ref != "admitted-after-expiry" {
		t.Fatalf("expected expired reservation to be pruned, got ref=%q err=%v", ref, err)
	}
}
