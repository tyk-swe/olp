package providers

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/providers/probe"
)

func TestGrantImportClientReturnsIsolatedEphemeralClients(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var addrs []string
	var resumed []bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		addrs = append(addrs, r.RemoteAddr)
		resumed = append(resumed, r.TLS != nil && r.TLS.DidResume)
		mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	stored, err := json.Marshal(connection.Configuration{
		Identity: config.Identity[*string]{
			Kind:            connectors.KindPlugin,
			AuthMode:        connectors.AuthGrant,
			ProfileID:       "codex-subscription",
			ProfileRevision: "rev-1",
			Endpoint:        new(srv.URL),
		},
		Options: connection.Options{
			Network: &egress.ConnectionOptions{TrustRootsPEM: certPEM},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := connection.Load(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	s := &Server{prober: probe.New(&policy, func(string) string { return "" }, nil, nil)}
	rec := &record{ID: "provider-import-1", Connection: prepared}
	target := GrantImportTarget{Target: rec.target(nil)}

	// Verify pooled Prober.Client rejects nil credential on this grant provider.
	if _, err := s.prober.Client(t.Context(), target.Target); err == nil {
		t.Fatal("prober.Client() with nil credential on AuthGrant provider succeeded, want error")
	}

	c1, err := s.GrantImportClient(t.Context(), target)
	if err != nil {
		t.Fatalf("GrantImportClient(1) error = %v", err)
	}
	defer c1.CloseIdleConnections()

	c2, err := s.GrantImportClient(t.Context(), target)
	if err != nil {
		t.Fatalf("GrantImportClient(2) error = %v", err)
	}
	defer c2.CloseIdleConnections()

	if c1 == c2 || c1.Transport == c2.Transport {
		t.Fatal("GrantImportClient returned shared client/transport across distinct imports")
	}

	for i, client := range []*http.Client{c1, c2} {
		resp, err := client.Get(srv.URL + "/oauth/token")
		if err != nil {
			t.Fatalf("import client %d GET failed: %v", i+1, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	mu.Lock()
	defer mu.Unlock()
	if len(addrs) != 2 {
		t.Fatalf("observed %d requests, want 2", len(addrs))
	}
	if addrs[0] == addrs[1] {
		t.Fatalf("distinct GrantImportClient calls reused TCP socket %q", addrs[0])
	}
	if resumed[1] {
		t.Fatal("second GrantImportClient call resumed TLS session from first")
	}
}

func TestEnrollmentStandingReplyAndAuditEvent(t *testing.T) {
	t.Parallel()
	current := &record{ID: "provider-1", ETag: "etag-1"}
	terminal := problem.Fail(422, "grant_enrollment_failed", "upstream rejected device code")
	wantFailedEvent := access.Event{Action: grantEnrollAction, Resource: "provider", ID: "provider-1", Failed: true}

	t.Run("terminal Standing.Failure returns error and audits failure", func(t *testing.T) {
		t.Parallel()
		standing := grants.Standing{Ended: true, Failure: terminal}
		reply, err := enrollmentStandingReply(current, standing)
		if !errors.Is(err, terminal) {
			t.Fatalf("err = %v, want %v", err, terminal)
		}
		if reply.Status != 0 {
			t.Fatalf("reply status = %d, want 0", reply.Status)
		}
		if got := enrollmentAuditEvent(current.ID, standing); got != wantFailedEvent {
			t.Fatalf("event = %+v, want %+v", got, wantFailedEvent)
		}
	})

	t.Run("ended denied and expired standings return 200 and audit failure", func(t *testing.T) {
		t.Parallel()
		for _, status := range []grants.Status{grants.Denied, grants.Expired} {
			standing := grants.Standing{Status: status, Ended: true}
			reply, err := enrollmentStandingReply(current, standing)
			if err != nil {
				t.Fatalf("status %s returned unexpected error: %v", status, err)
			}
			if reply.Status != http.StatusOK {
				t.Fatalf("status %s reply status = %d, want 200", status, reply.Status)
			}
			if got := enrollmentAuditEvent(current.ID, standing); got != wantFailedEvent {
				t.Fatalf("status %s event = %+v, want %+v", status, got, wantFailedEvent)
			}
		}
	})

	t.Run("pending standing returns 200 and writes no audit event", func(t *testing.T) {
		t.Parallel()
		standing := grants.Standing{Status: grants.Pending, Interval: 5 * time.Second}
		reply, err := enrollmentStandingReply(current, standing)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("reply status = %d, want 200", reply.Status)
		}
		if got := enrollmentAuditEvent(current.ID, standing); got != (access.Event{}) {
			t.Fatalf("event = %+v, want zero event", got)
		}
	})
}
