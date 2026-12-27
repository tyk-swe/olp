//go:build integration

package integration_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code/runner"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestCodeRunnerRelay(t *testing.T) {
	t.Parallel()
	vault := secrets.SecretStore{Installation: uuid.NewString(), Keys: keyRing(t, "01")}
	owner := runner.NewRelay(harness.Valkey(t), vault)
	caller := runner.NewRelay(harness.Valkey(t), vault)
	session := uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var attempts atomic.Int32
	canceled := make(chan struct{})
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	done, stop, err := owner.Listen(t.Context(), session, func(run context.Context, data []byte) (*http.Response, error) {
		if until, ok := run.Deadline(); !ok || !until.Equal(deadline) {
			return nil, context.DeadlineExceeded
		}
		switch string(data) {
		case "stream":
			attempts.Add(1)
			context.AfterFunc(run, func() { close(canceled) })
			return &http.Response{StatusCode: 201, Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}, "Set-Cookie": {"private"}}, Body: reader}, nil
		case "invalid":
			return nil, problem.Fail(http.StatusBadRequest, "invalid_command", "Invalid command")
		case "command":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("done"))}, nil
		default:
			return nil, io.ErrUnexpectedEOF
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	stream, abort := context.WithCancel(ctx)
	defer abort()
	res, err := caller.Call(stream, session, []byte("stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 201 || len(res.Header) != 1 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal("unexpected response metadata")
	}
	second := make(chan struct{})
	go func() {
		_, _ = io.WriteString(writer, "first")
		if _, err := io.WriteString(writer, "second"); err == nil {
			close(second)
		}
	}()
	buf := make([]byte, 4)
	if _, err := io.ReadFull(res.Body, buf); err != nil || string(buf) != "firs" {
		t.Fatalf("missing first chunk, %v", err)
	}
	bad, refusal := caller.Call(ctx, session, []byte("invalid"))
	if bad != nil {
		_ = bad.Body.Close()
	}
	if p, ok := errors.AsType[*problem.Problem](refusal); !ok || p.Status != http.StatusBadRequest || p.Code != "invalid_command" || p.Detail != "Invalid command" {
		t.Fatalf("lost command refusal: %v", refusal)
	}
	command, err := caller.Call(ctx, session, []byte("command"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Body.Close() }()
	if b, err := io.ReadAll(command.Body); err != nil || string(b) != "done" {
		t.Fatalf("overlapping command failed, %v", err)
	}
	select {
	case <-second:
		t.Fatal("owner read ahead while the first chunk was blocked")
	default:
	}
	rest := make([]byte, 7)
	if _, err := io.ReadFull(res.Body, rest); err != nil || string(rest) != "tsecond" {
		t.Fatalf("stream failed to resume, %v", err)
	}
	abort()
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("owner missed cancellation")
	}
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Fatal("cancellation appeared as clean EOF")
	}
	stop()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("relay subscription never stopped")
	}
	if response, err := caller.Call(ctx, session, []byte("stream")); err == nil {
		_ = response.Body.Close()
		t.Fatal("unavailable session accepted a call")
	}
	if attempts.Load() != 1 {
		t.Fatal("stream was replayed")
	}
}

func TestCodeRunnerRelayTruncatedStream(t *testing.T) {
	t.Parallel()
	vault := secrets.SecretStore{Installation: uuid.NewString(), Keys: keyRing(t, "02")}
	owner := runner.NewRelay(harness.Valkey(t), vault)
	caller := runner.NewRelay(harness.Valkey(t), vault)
	session := uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var attempts atomic.Int32
	partial := strings.Repeat("partial", 20000)
	_, stop, err := owner.Listen(ctx, session, func(context.Context, []byte) (*http.Response, error) {
		attempts.Add(1)
		body := io.MultiReader(strings.NewReader(partial), iotest.ErrReader(io.ErrUnexpectedEOF))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	resp, err := caller.Call(ctx, session, []byte("stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err == nil || string(got) != partial || ctx.Err() != nil || attempts.Load() != 1 {
		t.Fatal("expected partial data and a stream error from one attempt")
	}
}

type wakeDriver struct {
	runtime.Driver
	ready func(string)
}

func (d wakeDriver) StartRunner(_ context.Context, s runtime.RunnerSpec) (runtime.ContainerRef, error) {
	d.ready(s.RunnerID)
	return "awake", nil
}

func TestCodeRunnerWakeRelay(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project, build, id := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1,'owner@example.test','Owner','owner',$1)`, owner)
	mustExec(t, pool, `INSERT INTO olp.projects(id,name,etag,created_by) VALUES($1,'wake',$1,$2)`, project, owner)
	store := bundles.PostgresStore{Pool: pool}
	digest, err := store.Put(t.Context(), []byte("bundle"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO olp.code_plugin_builds(id,digest,manifest,approved_by,bundle_digest) VALUES($1,$2,'{}',$3,$2)`, build, digest, owner)
	mustExec(t, pool, `INSERT INTO olp.code_plugin_runners(id,project_id,owner_id,build_id,placement,name,provider,fingerprint,settings_digest,etag,execution_mode,desired_state,runtime_state)
 VALUES($1,$2,$3,$4,'managed','demo','chat',$5,$5,$1,'container','sleeping','sleeping')`, id, project, owner, build, digest)
	cfg := runtime.Config{InstallationID: uuid.NewString(), WakeTimeout: 5 * time.Second}
	client := harness.Valkey(t)
	gateway := runtime.NewOrchestrator(nil, pool, store, client, cfg, nil)
	control := runtime.NewOrchestrator(wakeDriver{ready: gateway.NotifyReady}, pool, store, harness.Valkey(t), cfg, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go control.ListenForWakes(ctx)
	for {
		subscribers, err := client.Do(ctx, "PUBLISH", coordination.Namespace(cfg.InstallationID)+"runner-wake", "")
		if err != nil {
			t.Fatal(err)
		}
		if subscribers == int64(1) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := gateway.EnsureOnline(ctx, id); err != nil {
		t.Fatal(err)
	}
	var state, ref string
	if err := pool.QueryRow(ctx, `SELECT runtime_state,container_ref FROM olp.code_plugin_runners WHERE id=$1`, id).Scan(&state, &ref); err != nil || state != "running" || ref != "awake" {
		t.Fatal("runner did not wake", err)
	}
}

type capacityTestDriver struct {
	runtime.Driver
	mu          sync.Mutex
	live        []runtime.ContainerRef
	onStart     func(runtime.RunnerSpec) (runtime.ContainerRef, error)
	notifyReady func(string)
}

func (d *capacityTestDriver) ListManaged(context.Context) ([]runtime.ContainerRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]runtime.ContainerRef, len(d.live))
	copy(out, d.live)
	return out, nil
}

func (d *capacityTestDriver) StartRunner(_ context.Context, s runtime.RunnerSpec) (runtime.ContainerRef, error) {
	ref, err := d.onStart(s)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	d.live = append(d.live, ref)
	d.mu.Unlock()
	if d.notifyReady != nil {
		d.notifyReady(s.RunnerID)
	}
	return ref, nil
}

func (d *capacityTestDriver) Stop(context.Context, runtime.ContainerRef) error { return nil }

func TestCodeRunnerCapacityReservation(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project, build := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1,'cap@example.test','Cap','owner',$1)`, owner)
	mustExec(t, pool, `INSERT INTO olp.projects(id,name,etag,created_by) VALUES($1,'cap',$1,$2)`, project, owner)
	store := bundles.PostgresStore{Pool: pool}
	digest, err := store.Put(t.Context(), []byte("bundle"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO olp.code_plugin_builds(id,digest,manifest,approved_by,bundle_digest) VALUES($1,$2,'{}',$3,$2)`, build, digest, owner)

	insertRunner := func(name string) string {
		id := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.code_plugin_runners(id,project_id,owner_id,build_id,placement,name,provider,fingerprint,settings_digest,etag,execution_mode,desired_state,runtime_state)
 VALUES($1,$2,$3,$4,'managed',$5,'chat',$6,$7,$1,'container','sleeping','sleeping')`, id, project, owner, build, name, runtime.Token(), digest)
		return id
	}
	r1, r2, r3 := insertRunner("r1"), insertRunner("r2"), insertRunner("r3")

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	driver := &capacityTestDriver{
		onStart: func(s runtime.RunnerSpec) (runtime.ContainerRef, error) {
			entered <- struct{}{}
			<-release
			return runtime.ContainerRef("ctr-" + s.RunnerID), nil
		},
	}

	cfg := runtime.Config{InstallationID: uuid.NewString(), MaxContainers: 2, WakeTimeout: 5 * time.Second}
	replicaA := runtime.NewOrchestrator(driver, pool, store, harness.Valkey(t), cfg, nil)
	replicaB := runtime.NewOrchestrator(driver, pool, store, harness.Valkey(t), cfg, nil)
	driver.notifyReady = replicaA.NotifyReady

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { errs <- replicaA.Start(ctx, r1) })
	wg.Go(func() { errs <- replicaB.Start(ctx, r2) })

	for range 2 {
		select {
		case <-entered:
		case err := <-errs:
			close(release)
			wg.Wait()
			t.Fatalf("concurrent Start failed before overlap: %v", err)
		case <-time.After(3 * time.Second):
			close(release)
			wg.Wait()
			t.Fatal("concurrent Starts across replicas did not overlap")
		}
	}

	// Both slots are reserved in Valkey; a third Start must fail with 409 container_limit.
	err = replicaA.Start(ctx, r3)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != 409 || p.Code != "container_limit" {
		close(release)
		wg.Wait()
		t.Fatalf("got %v, want 409 container_limit", err)
	}

	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Start error: %v", err)
		}
	}

	// Verify expired Valkey tokens from a crashed replica are pruned automatically by the Lua script.
	r4 := insertRunner("r4")
	expireDriver := &capacityTestDriver{
		onStart: func(s runtime.RunnerSpec) (runtime.ContainerRef, error) {
			return runtime.ContainerRef("ctr-" + s.RunnerID), nil
		},
	}
	expireCfg := runtime.Config{InstallationID: uuid.NewString(), MaxContainers: 1, WakeTimeout: 2 * time.Second}
	vk := harness.Valkey(t)
	expireOrch := runtime.NewOrchestrator(expireDriver, pool, store, vk, expireCfg, nil)
	expireDriver.notifyReady = expireOrch.NotifyReady

	pendingKey := coordination.Namespace(expireCfg.InstallationID) + "runner:capacity:pending"
	if _, err := vk.Do(ctx, "ZADD", pendingKey, strconv.FormatInt(time.Now().Add(120*time.Millisecond).UnixMilli(), 10), "crashed-token"); err != nil {
		t.Fatal(err)
	}
	err = expireOrch.Start(ctx, r4)
	if !errors.As(err, &p) || p.Status != 409 || p.Code != "container_limit" {
		t.Fatalf("got %v, want 409 container_limit while leaked token is active", err)
	}

	time.Sleep(160 * time.Millisecond)
	r5 := insertRunner("r5")
	if err := expireOrch.Start(ctx, r5); err != nil {
		t.Fatalf("expected expired token to be pruned in Valkey, got: %v", err)
	}
}
