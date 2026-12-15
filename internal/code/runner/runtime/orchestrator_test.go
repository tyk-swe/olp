package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type fakeDriver struct {
	health        error
	start         func(RunnerSpec)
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
func (d *fakeDriver) ListManaged(context.Context) ([]ContainerRef, error) {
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
