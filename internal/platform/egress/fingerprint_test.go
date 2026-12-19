package egress

import (
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

func serverTrustRootsPEM(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("test server has no certificate")
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
}

func TestClaudeCodeNodeClientHelloSpecShape(t *testing.T) {
	spec := ClaudeCodeNodeClientHelloSpec()
	if len(spec.CipherSuites) != 17 {
		t.Fatalf("expected 17 cipher suites, got %d", len(spec.CipherSuites))
	}
	if len(spec.Extensions) == 0 {
		t.Fatal("expected extensions")
	}
	if _, ok := spec.Extensions[len(spec.Extensions)-1].(*utls.UtlsPreSharedKeyExtension); !ok {
		t.Fatalf("last extension must be UtlsPreSharedKeyExtension, got %T", spec.Extensions[len(spec.Extensions)-1])
	}
	var alpn []string
	var curves []utls.CurveID
	var hasPadding bool
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *utls.ALPNExtension:
			alpn = e.AlpnProtocols
		case *utls.SupportedCurvesExtension:
			curves = e.Curves
		case *utls.UtlsPaddingExtension:
			hasPadding = true
		}
	}
	if len(alpn) != 1 || alpn[0] != "http/1.1" {
		t.Fatalf("expected ALPN [http/1.1], got %v", alpn)
	}
	wantCurves := []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}
	if len(curves) != len(wantCurves) || curves[0] != wantCurves[0] || curves[1] != wantCurves[1] || curves[2] != wantCurves[2] {
		t.Fatalf("expected curves %v, got %v", wantCurves, curves)
	}
	if !hasPadding {
		t.Fatal("expected BoringPaddingStyle UtlsPaddingExtension")
	}
}

func TestFingerprintProfilesRoundTripAndSSRF(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rootsPEM := serverTrustRootsPEM(t, srv)
	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	netOpts := &ConnectionOptions{TrustRootsPEM: rootsPEM}

	for _, tc := range []struct {
		name      string
		profile   FingerprintProfile
		wantProto string
	}{
		{"default", ProfileDefault, "HTTP/2.0"},
		{"claude-node-tls", ProfileClaudeCodeNodeTLS, "HTTP/1.1"},
		{"chrome-auto-h2", ProfileChromeAuto, "HTTP/2.0"},
		{"http1-strict", ProfileHTTP1Strict, "HTTP/1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := loopback.FingerprintClient(
				"acct-"+tc.name,
				FingerprintConfig{Profile: tc.profile},
				WithConnectionOptions(netOpts),
				WithResponseHeaderTimeout(5*time.Second),
			)
			if err != nil {
				t.Fatalf("FingerprintClient(%s): %v", tc.profile, err)
			}
			resp, err := client.Get(srv.URL + "/v1/messages")
			if err != nil {
				t.Fatalf("GET failed: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(body) != "ok" {
				t.Fatalf("body = %q, want ok", body)
			}
			if got := resp.Header.Get("X-Proto"); got != tc.wantProto {
				t.Fatalf("proto = %q, want %q", got, tc.wantProto)
			}

			// Verify SSRF block when policy does not allow loopback.
			blockedClient, err := (Policy{Strict: true}).FingerprintClient(
				"acct-blocked-"+tc.name,
				FingerprintConfig{Profile: tc.profile},
				WithConnectionOptions(netOpts),
			)
			if err != nil {
				t.Fatalf("blocked FingerprintClient: %v", err)
			}
			blockedResp, err := blockedClient.Get(srv.URL + "/v1/messages")
			if blockedResp != nil {
				_ = blockedResp.Body.Close()
			}
			if !errors.Is(err, ErrUnsafeDestination) {
				t.Fatalf("expected ErrUnsafeDestination for loopback without policy exception, got %v", err)
			}
		})
	}
}

func TestProfileChromeAutoFallsBackToHTTP11(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "h1-ok")
	}))
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-h1",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	resp, err := client.Get(srv.URL + "/v1/responses")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "h1-ok" || resp.Header.Get("X-Proto") != "HTTP/1.1" {
		t.Fatalf("got body=%q proto=%q, want h1-ok / HTTP/1.1", body, resp.Header.Get("X-Proto"))
	}
}
