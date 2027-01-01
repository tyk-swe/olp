package codeimport

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
	"github.com/tyk-swe/olp/plugin/abi"
)

type stubVerifiableImport struct {
	endpoint string
	account  string
}

func (s stubVerifiableImport) call(ctx context.Context, client *http.Client, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint+path, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.ReadAll(resp.Body)
	return resp.Body.Close()
}

func (s stubVerifiableImport) Verify(ctx context.Context, client *http.Client) (abi.GrantRefresh, error) {
	if err := s.call(ctx, client, "/verify"); err != nil {
		return abi.GrantRefresh{}, err
	}
	return abi.GrantRefresh{
		Profile:      "claude-subscription",
		RefreshToken: "rt-" + s.account,
		Facts:        map[string]string{"account": s.account},
	}, nil
}

func (s stubVerifiableImport) VerifyWithAccessToken(ctx context.Context, client *http.Client, _ string) (abi.GrantRefresh, error) {
	if err := s.call(ctx, client, "/verify-access"); err != nil {
		return abi.GrantRefresh{}, err
	}
	return abi.GrantRefresh{
		Profile:      "claude-subscription",
		RefreshToken: "rt-" + s.account,
		Facts:        map[string]string{"account": s.account},
	}, nil
}

func (s stubVerifiableImport) Secrets() []string { return []string{"secret-" + s.account} }

func TestGrantImportClientReusesWithinImportAndIsolatesAcrossImports(t *testing.T) {
	t.Parallel()

	type requestRecord struct {
		path       string
		remoteAddr string
		didResume  bool
	}

	var mu sync.Mutex
	var records []requestRecord
	closed := make(chan string, 16)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		records = append(records, requestRecord{
			path:       r.URL.Path,
			remoteAddr: r.RemoteAddr,
			didResume:  r.TLS != nil && r.TLS.DidResume,
		})
		mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- conn.RemoteAddr().String():
			default:
			}
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	stored, err := json.Marshal(connection.Configuration{
		Identity: config.Identity[*string]{
			Kind:            connectors.KindPlugin,
			AuthMode:        connectors.AuthGrant,
			ProfileID:       "claude-subscription",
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
	providerServer := providers.New(providers.Deps{Egress: &policy, Getenv: func(string) string { return "" }})
	target := providers.GrantImportTarget{
		Target: probe.Target{ProviderID: "provider-claude-1", Connection: prepared},
	}

	runImport := func(account string) (*http.Client, []requestRecord) {
		t.Helper()
		client, err := providerServer.GrantImportClient(t.Context(), target)
		if err != nil {
			t.Fatalf("GrantImportClient(%s) error = %v", account, err)
		}
		defer client.CloseIdleConnections()

		mu.Lock()
		startIdx := len(records)
		mu.Unlock()

		cred, err := verifyCredentialImport(
			t.Context(),
			client,
			stubVerifiableImport{endpoint: srv.URL, account: account},
			func(facts map[string]string) string { return facts["account"] },
		)
		if err != nil {
			t.Fatalf("verifyCredentialImport(%s) error = %v", account, err)
		}
		// Simulate RefreshGrant using the same per-import client.
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/refresh", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("refresh(%s) error = %v", account, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		grant := abi.Grant{
			AccessToken: "at-" + account,
			Principal:   account,
			Facts:       map[string]string{"account": account},
		}
		if !cred.matches(t.Context(), client, grant) {
			t.Fatalf("matches(%s) = false, want true", account)
		}

		mu.Lock()
		got := append([]requestRecord(nil), records[startIdx:]...)
		mu.Unlock()
		return client, got
	}

	c1, r1 := runImport("acct-1")
	// Verify idle connection from first import is closed after runImport returns.
	waitClosed := func(wantAddr string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case addr := <-closed:
				if addr == wantAddr {
					return
				}
			case <-deadline:
				t.Fatalf("idle connection %q was not closed after CloseIdleConnections()", wantAddr)
			}
		}
	}

	if len(r1) != 3 {
		t.Fatalf("import 1 made %d requests, want 3", len(r1))
	}
	if r1[0].remoteAddr != r1[1].remoteAddr || r1[1].remoteAddr != r1[2].remoteAddr {
		t.Fatalf("single import did not reuse its dedicated client connection across Verify, Refresh, and matches: %+v", r1)
	}
	waitClosed(r1[0].remoteAddr)

	c2, r2 := runImport("acct-2")
	if c1 == c2 || c1.Transport == c2.Transport {
		t.Fatal("two imports on the same provider shared *http.Client or Transport")
	}
	if len(r2) != 3 {
		t.Fatalf("import 2 made %d requests, want 3", len(r2))
	}
	if r2[0].remoteAddr != r2[1].remoteAddr || r2[1].remoteAddr != r2[2].remoteAddr {
		t.Fatalf("second import did not reuse its dedicated client connection: %+v", r2)
	}
	if r1[0].remoteAddr == r2[0].remoteAddr {
		t.Fatalf("second import reused TCP socket %q from first import", r1[0].remoteAddr)
	}
	if r2[0].didResume {
		t.Fatal("second import resumed TLS session ticket from first import")
	}
	waitClosed(r2[0].remoteAddr)
}
