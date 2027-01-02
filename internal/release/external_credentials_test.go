package release

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/routing"
)

type scriptedSecrets struct {
	calls      atomic.Int32
	fail, hang atomic.Bool
}

func (s *scriptedSecrets) Resolve(ctx context.Context, _ store.Reference) ([]byte, error) {
	s.calls.Add(1)
	if s.hang.Load() {
		<-ctx.Done()
	}
	select {
	case <-time.After(50 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if s.fail.Load() {
		return nil, store.ErrUnavailable
	}
	return []byte("external-secret"), nil
}

func externalFixture(t *testing.T) (*Manager, *Release, *scriptedSecrets) {
	t.Helper()
	secrets := &scriptedSecrets{}
	m := NewManager(ManagerConfig{ExternalSecrets: secrets, Log: slog.New(slog.DiscardHandler)})
	t.Cleanup(func() {
		m.cancelTask()
		m.wg.Wait()
	})
	release := &Release{references: map[string]store.Reference{"cred": {Store: "fixture", SecretID: "s"}}}
	m.release.Store(release)
	return m, release, secrets
}

func useExternal(t *testing.T, ctx context.Context, m *Manager, release *Release) error {
	t.Helper()
	m.authority.Store(&authorityState{loaded: true, readAt: time.Now()})
	value, _, err := m.Secret(ctx, release, "cred")
	if err == nil && string(value) != "external-secret" {
		t.Errorf("secret = %q", value)
	}
	return err
}

func TestExternalCredentialServesAcrossCacheExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, release, secrets := externalFixture(t)
		if err := useExternal(t, t.Context(), m, release); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		polling, stopPolling := context.WithCancel(t.Context())
		var poller sync.WaitGroup
		poller.Go(func() {
			ticker := time.NewTicker(PollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-polling.Done():
					return
				case <-ticker.C:
					if err := m.refreshExternalCredentials(polling); err != nil && polling.Err() == nil {
						t.Errorf("poll: %v", err)
					}
				}
			}
		})
		for range 1800 {
			time.Sleep(100 * time.Millisecond)
			if err := useExternal(t, t.Context(), m, release); err != nil {
				t.Fatalf("healthy store refused a request: %v", err)
			}
		}

		// Without a poll to renew it, requests for an expired value share one lookup.
		stopPolling()
		poller.Wait()
		time.Sleep(2 * externalCredentialTTL)
		before := secrets.calls.Load()
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if err := useExternal(t, t.Context(), m, release); err != nil {
					t.Errorf("request during lookup refused: %v", err)
				}
			})
		}
		wg.Wait()
		if got := secrets.calls.Load() - before; got != 1 {
			t.Fatalf("lookups = %d, want 1", got)
		}
	})
}

func TestExternalCredentialHungStoreFailsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, release, secrets := externalFixture(t)
		secrets.hang.Store(true)

		// The gateway cancels an attempt that outlives its target timeout.
		attempt, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if err := useExternal(t, attempt, m, release); !errors.Is(err, ErrCredentialUnavailable) {
			t.Fatalf("abandoned request: %v", err)
		}
		time.Sleep(PollInterval)

		if got := m.Eligibility("cred"); got != routing.ExternalUnavailable {
			t.Fatalf("eligibility = %q", got)
		}
		start := time.Now()
		if err := useExternal(t, t.Context(), m, release); !errors.Is(err, ErrCredentialUnavailable) {
			t.Fatalf("later request: %v", err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("later request waited %v on the hung store", waited)
		}
	})
}

func TestExternalCredentialFailsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, release, secrets := externalFixture(t)

		// A caller that gives up does not mark the store as failing.
		gone, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Millisecond, cancel)
		if err := useExternal(t, gone, m, release); !errors.Is(err, ErrCredentialUnavailable) {
			t.Fatalf("abandoned request: %v", err)
		}
		if err := useExternal(t, t.Context(), m, release); err != nil {
			t.Fatalf("request after an abandoned one: %v", err)
		}

		// A failed early renewal keeps the value only until it expires.
		secrets.fail.Store(true)
		time.Sleep(externalCredentialTTL - time.Second)
		if err := m.refreshExternalCredentials(t.Context()); err == nil {
			t.Fatal("failed renewal went unreported")
		}
		if err := useExternal(t, t.Context(), m, release); err != nil {
			t.Fatalf("unexpired value refused: %v", err)
		}
		time.Sleep(time.Second)
		before := secrets.calls.Load()
		for range 2 {
			if err := useExternal(t, t.Context(), m, release); !errors.Is(err, ErrCredentialUnavailable) {
				t.Fatalf("expired value with a failing store: %v", err)
			}
		}
		if got := secrets.calls.Load() - before; got != 1 {
			t.Fatalf("lookups = %d, want 1", got)
		}
		if got := m.Eligibility("cred"); got != routing.ExternalUnavailable {
			t.Fatalf("eligibility = %q", got)
		}

		secrets.fail.Store(false)
		time.Sleep(PollInterval)
		if err := m.refreshExternalCredentials(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := useExternal(t, t.Context(), m, release); err != nil {
			t.Fatalf("recovered store: %v", err)
		}
	})
}
