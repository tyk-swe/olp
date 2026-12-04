package release

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/providerconfig"
	"github.com/tyk-swe/olp/internal/routing"
)

func grantCandidate(sequence, generation int64, credentialID string) *releaseCandidate {
	return &releaseCandidate{
		baseSequence: sequence - 1,
		release: &Release{Sequence: sequence, snapshot: (&routing.Snapshot{Providers: map[string]routing.Provider{
			"provider": {ID: "provider", Identity: providerconfig.Identity[string]{AuthMode: connectors.AuthGrant}, Slots: []routing.Slot{{CredentialID: &credentialID}}},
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
