//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/plugin/abi"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestRuntimeChangeNotificationRefreshesAuthorityBeforePolling(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	installing := make(chan time.Duration, 1)
	resume := make(chan struct{})
	manager := release.NewManager(release.ManagerConfig{
		SyncSharedQuotas: func(ctx context.Context, _, _ *routing.View, _ ...string) error {
			deadline, _ := ctx.Deadline()
			installing <- time.Until(deadline)
			select {
			case <-resume:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation),
		Log: slog.New(slog.DiscardHandler), Hostname: uuid.NewString(),
	})
	startup, stopStartup := context.WithCancel(t.Context())
	err = manager.Start(startup, nil)
	stopStartup()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.StopContext(ctx); err != nil {
			t.Errorf("stop runtime manager: %v", err)
		}
	})
	bump := func() int64 {
		t.Helper()
		generation, err := database.WithTxValue(t.Context(), pool, func(tx pgx.Tx) (release.AuthorityGeneration, error) {
			return release.AdvanceAuthority(t.Context(), tx)
		})
		if err != nil {
			t.Fatal(err)
		}
		return generation.Sequence
	}
	initial := manager.Authority().Sequence
	harness.Eventually(t, "listener receives an authority change", 2*time.Second, func() (bool, string) {
		if current := manager.Authority().Sequence; current > initial {
			return true, ""
		}
		return false, fmt.Sprintf("waiting for authority generation %d", bump())
	})
	owner, _ := keyOwner(t, pool)
	published, err := database.WithTxValue(t.Context(), pool, func(tx pgx.Tx) (release.Published, error) { return release.Publish(t.Context(), tx, owner) })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case budget := <-installing:
		if budget <= release.PollInterval {
			t.Fatalf("installation has only one poll interval: %v", budget)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("release notification did not start installation")
	}
	sequence := bump()
	harness.Eventually(t, "authority refresh while release installation is blocked", 2*time.Second, func() (bool, string) {
		current := manager.Authority().Sequence
		return current >= sequence, fmt.Sprintf("installed authority %d, waiting for %d", current, sequence)
	})
	if manager.Release().Sequence >= published.Sequence {
		t.Fatal("incomplete release became visible")
	}
	close(resume)
	harness.Eventually(t, "release installation after synchronization", 2*time.Second, func() (bool, string) {
		current := manager.Release().Sequence
		return current == published.Sequence, fmt.Sprintf("installed release %d, waiting for %d", current, published.Sequence)
	})
}

func TestPublishingDoesNotWaitForAnAuthorityEdit(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	actor, _ := keyOwner(t, pool)
	edit, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = edit.Rollback(context.Background()) }()
	generation, err := release.AdvanceAuthority(t.Context(), edit)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	published, err := release.Publish(ctx, tx, actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := edit.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	manager := release.NewManager(release.ManagerConfig{Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation), Log: slog.New(slog.DiscardHandler), Hostname: uuid.NewString()})
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if current := manager.Authority(); current.ID != generation.ID || current.Sequence != generation.Sequence || manager.Release().ID != published.ID || manager.Release().Sequence != published.Sequence {
		t.Fatalf("runtime missed a committed generation: authority=%+v release=%d", current, manager.Release().Sequence)
	}
}

func TestRejectedReleaseRemainsPendingAndRetries(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	var reject atomic.Bool
	m := release.NewManager(release.ManagerConfig{
		Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation), Log: slog.New(slog.DiscardHandler), Hostname: uuid.NewString(),
		SyncSharedQuotas: func(context.Context, *routing.View, *routing.View, ...string) error {
			if reject.Load() {
				return errors.New("quota state unavailable")
			}
			return nil
		},
	})
	publish := func() release.Published {
		t.Helper()
		change, err := database.WithTxValue(t.Context(), pool, func(tx pgx.Tx) (release.Published, error) { return release.Publish(t.Context(), tx, owner) })
		if err != nil {
			t.Fatal(err)
		}
		return change
	}
	first := publish()
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	reject.Store(true)
	next := publish()
	if err := m.Refresh(t.Context()); err == nil || m.Release().ID != first.ID || m.DesiredGeneration() != next.Sequence {
		t.Fatalf("release after failed install: current=%s desired=%d err=%v", m.Release().ID, m.DesiredGeneration(), err)
	}
	if err := m.Refresh(t.Context()); err == nil {
		t.Fatal("repeated rejection returned success")
	}
	var failed bool
	if err := pool.QueryRow(t.Context(), "SELECT failed FROM olp.runtime_install_status WHERE desired_generation=$1 AND installed_generation=$2", next.Sequence, first.Sequence).Scan(&failed); err != nil || !failed {
		t.Fatalf("failed install was not reported: %v, %v", failed, err)
	}
	reject.Store(false)
	if err := m.Refresh(t.Context()); err != nil || m.Release().ID != next.ID {
		t.Fatalf("retry failed: current=%s desired=%s err=%v", m.Release().ID, next.ID, err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT failed FROM olp.runtime_install_status WHERE desired_generation=$1 AND installed_generation=$1", next.Sequence).Scan(&failed); err != nil || failed {
		t.Fatalf("retry did not clear failure: %v, %v", failed, err)
	}
}

func TestLargeReleaseWithColdGuardrailPluginOnOneConnection(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	keys, installation := notificationKeys(t, pool)
	cfg := pool.Config()
	cfg.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer single.Close()
	output := filepath.Join(t.TempDir(), "reference.wasm")
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-buildmode=c-shared", "-o", output, "../../plugin/reference")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOFLAGS=")
	if log, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, log)
	}
	module, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	runtime, err := plugins.NewRuntime(t.Context(), plugins.Interpreted, log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close(context.Background()) }()
	host := plugins.NewHost(runtime, single)
	defer host.Close(context.Background())
	manifest, err := runtime.Inspect(t.Context(), module)
	if err != nil {
		t.Fatal(err)
	}
	version := fmt.Sprintf("%x", sha256.Sum256(module))
	mustExec(t, pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,$2,$3,$4,$5,$6,$6,$6,now())`, version, abi.Version, encoded(t, manifest), module, len(module), owner)
	provider := uuid.NewString()
	registry := &guardrails.Registry{
		Definitions: map[string]guardrails.Revision{"plugin": {ID: "plugin", GuardrailID: "g", ProjectID: "installation", Type: "plugin", Configuration: encoded(t, guardrails.PluginSpec{ID: manifest.Name, Version: version}), TimeoutMS: 100, OnError: guardrail.FailClosed}},
		Policies:    map[string]guardrails.PolicyRevision{"policy": {ID: "policy", ProjectID: "installation", Entries: []guardrails.Entry{{RevisionID: "plugin", GuardrailID: "g", Phase: guardrail.Input, Action: guardrail.Block}}}},
	}
	for range 2000 {
		registry.Attachments = append(registry.Attachments, guardrails.Attachment{ID: uuid.NewString(), Scope: guardrail.KeyScope, ScopeID: uuid.NewString(), PolicyRevisionID: "policy"})
	}
	snapshot := routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1}, Guardrails: registry, Routes: map[string]routing.Route{},
		Providers: map[string]routing.Provider{provider: {ID: provider, Name: provider, Enabled: true, RevisionID: uuid.NewString(), Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"}, Options: config.Options[string]{VendorID: "openai"}, Capabilities: []routing.Capability{{Model: "wire-model", Operation: "generation", Surface: "openai", Mode: "unary"}}}},
	}
	for n := range 40 {
		slug := fmt.Sprintf("route-%d", n)
		id, target := uuid.NewString(), uuid.NewString()
		snapshot.Routes[slug] = routing.Route{ID: id, Slug: slug, RoutingID: id, OverallTimeout: 3000, MaxAttempts: 1, Operations: []string{"generation"}, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}, Targets: []routing.Target{{ID: target, RoutingID: target, ProviderID: provider, ProviderModel: "wire-model", Weight: 1, Timeout: 1000}}}
	}
	digest, err := snapshot.Digest()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, "INSERT INTO olp.runtime_releases(id,sequence,sha256,snapshot,created_by) VALUES($1,1,$2,$3,$4)", snapshot.Generation.ID, digest, encoded(t, snapshot), owner)
	manager := release.NewManager(release.ManagerConfig{Pool: single, Keys: keys, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation), PrepareGuardrailPlugin: host.PinGuardrail, Log: log, Hostname: uuid.NewString()})
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	view := manager.Release().Snapshot()
	if manager.Release().ID != snapshot.Generation.ID || view.RouteCount() != len(snapshot.Routes) || !view.GuardrailEngine("route-39", registry.Attachments[1999].ScopeID).HasPhase(guardrail.Input) {
		t.Fatal("release missing route or key guardrail")
	}
}
