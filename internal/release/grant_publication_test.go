package release

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/routing"
)

func grantCandidate(sequence, generation int64, credentialID string) *releaseCandidate {
	return &releaseCandidate{
		baseSequence: sequence - 1,
		release: &Release{Sequence: sequence, snapshot: (&routing.Snapshot{Providers: map[string]routing.Provider{
			"provider": {ID: "provider", Identity: config.Identity[string]{AuthMode: connectors.AuthGrant}, Slots: []routing.Slot{{CredentialID: &credentialID}}},
		}}).ReadOnly()},
		grants: map[string]servedGrant{credentialID: {generation: generation, secret: []byte(strconv.FormatInt(generation, 10))}},
	}
}

func publishGrantCandidate(t *testing.T, m *Manager, candidate *releaseCandidate) bool {
	t.Helper()
	installed, err := m.publishRelease(t.Context(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	return installed
}

func TestReleasePublicationNotifiesOnlyAdvancedGrantGenerations(t *testing.T) {
	m := credentialManager(t, time.Now())
	notified := make(chan string, 3)
	m.grantRefreshed = func(providerID, credentialID string) { notified <- providerID + "/" + credentialID }
	publishGrantCandidate(t, m, grantCandidate(1, 1, "credential"))
	publishGrantCandidate(t, m, grantCandidate(2, 2, "credential"))
	publishGrantCandidate(t, m, grantCandidate(3, 2, "credential"))
	if err := m.StopContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(notified) != 1 || <-notified != "provider/credential" {
		t.Fatal("initial or unchanged seeds emitted a refresh, or advancement was not reported")
	}
}

func TestCredentialRefusedRequestsRefreshOncePerGenerationAndRetriesOnFailure(t *testing.T) {
	t.Parallel()
	unconfigured := credentialManager(t, time.Now())
	publishGrantCandidate(t, unconfigured, grantCandidate(1, 2, "credential"))
	unconfigured.CredentialRefused("credential", 2)
	if err := unconfigured.StopContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	calls := make(chan string, 4)
	var failFirst atomic.Bool
	failFirst.Store(true)
	m := NewManager(ManagerConfig{
		Installation: uuid.NewString(),
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Hostname:     "test-host",
		RequestGrantRefresh: func(_ context.Context, credentialID string, generation int64) error {
			calls <- credentialID + ":" + strconv.FormatInt(generation, 10)
			if failFirst.Swap(false) {
				return errors.New("temporary failure")
			}
			return nil
		},
	})
	m.authority.Store(&authorityState{loaded: true, readAt: time.Now(), ineligible: map[string]routing.Eligibility{"revoked": routing.Revoked}})
	publishGrantCandidate(t, m, grantCandidate(1, 2, "credential"))

	m.CredentialRefused("revoked", 1)
	m.CredentialRefused("credential", 0)
	m.CredentialRefused("credential", 1)
	m.CredentialRefused("credential", 2)
	m.wg.Wait()
	if got := <-calls; got != "credential:2" {
		t.Fatalf("first refresh request = %q, want credential:2", got)
	}

	m.CredentialRefused("credential", 2)
	m.CredentialRefused("credential", 2)
	if err := m.StopContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || <-calls != "credential:2" {
		t.Fatal("expected exactly one deduplicated retry refresh request")
	}
}

func TestSupersededReleaseKeepsGuardrailPluginUntilTheRequestEnds(t *testing.T) {
	unpinned := make(chan string, 3)
	manager := NewManager(ManagerConfig{
		Log: slog.New(slog.DiscardHandler),
		PrepareGuardrailPlugin: func(_ context.Context, digest string) (func(), error) {
			return func() { unpinned <- digest }, nil
		},
	})
	publish := func(sequence int64, version string) {
		t.Helper()
		candidate := grantCandidate(sequence, sequence, "credential")
		if err := manager.prepareDependencies(t.Context(), candidate, []string{version}); err != nil {
			t.Fatal(err)
		}
		publishGrantCandidate(t, manager, candidate)
	}
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	publish(1, first)
	active := manager.Release()
	publish(2, second)
	runtime.GC()
	publish(3, strings.Repeat("c", 64))
	runtime.GC()
	select {
	case digest := <-unpinned:
		if digest != second {
			t.Fatal("unloaded a plugin still in use by an admitted request")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unused plugin stayed pinned after its release was replaced")
	}
	runtime.KeepAlive(active)
	runtime.KeepAlive(manager)
}

func TestAbandonedCandidateReleasesPluginPinsImmediately(t *testing.T) {
	var pins atomic.Int64
	failure := errors.New("plugin unavailable")
	manager := NewManager(ManagerConfig{PrepareGuardrailPlugin: func(_ context.Context, version string) (func(), error) {
		if version == "unavailable" {
			return nil, failure
		}
		pins.Add(1)
		return func() { pins.Add(-1) }, nil
	}})
	if err := manager.prepareDependencies(t.Context(), grantCandidate(1, 1, "secret"), []string{"ok", "unavailable"}); !errors.Is(err, failure) || pins.Load() != 0 {
		t.Fatalf("partial preparation: %v, pins %d", err, pins.Load())
	}
	unresolved := grantCandidate(1, 1, "secret")
	unresolved.release.references = map[string]store.Reference{"credential": externalReference("1")}
	if err := manager.prepareDependencies(t.Context(), unresolved, []string{"ok"}); !errors.Is(err, ErrCredentialUnavailable) || pins.Load() != 0 {
		t.Fatalf("unresolved reference: %v, pins %d", err, pins.Load())
	}
	stale := grantCandidate(1, 1, "secret")
	if err := manager.prepareDependencies(t.Context(), stale, []string{"ok"}); err != nil {
		t.Fatal(err)
	}
	publishGrantCandidate(t, manager, grantCandidate(1, 1, "secret"))
	if publishGrantCandidate(t, manager, stale) || pins.Load() != 0 {
		t.Fatalf("superseded candidate pins %d", pins.Load())
	}
}
