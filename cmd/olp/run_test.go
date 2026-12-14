package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/surface/media"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/usage/delivery"
)

func TestControlNeverAnswersConsumerProtocolPathsWithTheConsole(t *testing.T) {
	public := http.NewServeMux()
	public.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("console")) })
	reservePublicPaths(public, Control)
	for _, request := range []struct{ method, path string }{
		{http.MethodPost, "/mcp?toolset_id=ts"},
		{http.MethodPost, "/a2a/agent"},
		{http.MethodGet, "/a2a/agent/.well-known/agent-card.json"},
	} {
		recorder := httptest.NewRecorder()
		public.ServeHTTP(recorder, httptest.NewRequest(request.method, request.path, nil))
		if recorder.Code != http.StatusNotFound || recorder.Body.String() == "console" {
			t.Errorf("%s %s answered %d %q, want a reserved 404", request.method, request.path, recorder.Code, recorder.Body.String())
		}
	}
	console := httptest.NewRecorder()
	Perimeter("https://example.invalid", public).ServeHTTP(console, httptest.NewRequest(http.MethodGet, "/mcp-servers", nil))
	if console.Body.String() != "console" || console.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("MCP Servers did not receive the console page and its perimeter headers")
	}
}

func TestReencryptDryRunAcceptsConfigurationFlagsBeforeIt(t *testing.T) {
	for _, options := range [][]string{
		{"--dry-run", "--database-url", "invalid"},
		{"--database-url", "invalid", "--dry-run"},
		{"--database-url", "invalid", "--dry-run=true"},
		{"--database-url", "invalid", "--dry-run=false"},
	} {
		args := append([]string{"master-key", "reencrypt"}, options...)
		if err := run(t.Context(), append(args, "--help")); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("reencrypt %v: %v, want help after accepted flags", options, err)
		}
	}
}

func TestRecoveryParsesResetMFAWithConfigurationFlags(t *testing.T) {
	t.Parallel()
	for _, options := range [][]string{
		{"--console-dir", "--reset-mfa"},
		{"--reset-mfa=false", "--console-dir", "assets"},
	} {
		args := append([]string{"account", "reset-password", "operator@example.test", "-", "--database-url", "invalid"}, options...)
		if err := run(t.Context(), append(args, "--help")); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("reset-password %v: %v, want help after accepted flags", options, err)
		}
	}
}

func TestMaintenanceHelpNamesTheInvokedCommand(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"migrate", "doctor", "master-key reencrypt", "account reset-password"} {
		args := strings.Fields(command)
		if command == "account reset-password" {
			args = append(args, "operator@example.test")
		}
		var out, stderr bytes.Buffer
		exit := runCLI(t.Context(), append(args, "--help"), func(string) string { return "" }, &out, &stderr)
		if exit != 0 || !strings.Contains(stderr.String(), "olp "+command) {
			t.Errorf("%s --help exited %d, missing command name in help", command, exit)
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestListenerLogsHandlerPanicsAsStructuredErrors(t *testing.T) {
	var output syncBuffer
	log := slog.New(slog.NewJSONHandler(&output, nil))
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("handler exploded") })
	listeners, err := bindListeners(t.Context(), []listenerConfig{{name: "public", address: "127.0.0.1:0", handler: handler}}, HTTPConfig{MaxConnections: 4, ConnectionMaxAgeSeconds: 60, ConnectionDrainTimeoutSeconds: 1}, t.Context(), log)
	if err != nil {
		t.Fatal(err)
	}
	listener := listeners[0]
	go func() { _ = listener.server.Serve(listener.socket) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = listener.server.Shutdown(ctx)
	})
	if response, err := http.Get("http://" + listener.socket.Addr().String()); err == nil {
		_ = response.Body.Close()
		t.Fatalf("a panicking handler answered %d", response.StatusCode)
	}
	for line := range strings.Lines(output.String()) {
		var record struct{ Level, Msg string }
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" && strings.Contains(record.Msg, "handler exploded") {
			return
		}
	}
	t.Fatalf("no structured error record for the handler panic in %q", output.String())
}

func TestPanickingWorkerCancelsTheProcessWithItsCause(t *testing.T) {
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	var logs syncBuffer
	var workers sync.WaitGroup
	workers.Go(supervisor(slog.New(slog.NewJSONHandler(&logs, nil)), stop)(func() { panic("ledger corrupted") }))
	workers.Wait()
	<-ctx.Done()
	crash, ok := errors.AsType[*panics.Error](context.Cause(ctx))
	if !ok {
		t.Fatalf("cause = %v, want the worker panic", context.Cause(ctx))
	}
	if crash.Value != "ledger corrupted" || !strings.Contains(logs.String(), `"panic":"ledger corrupted"`) {
		t.Fatalf("panic %v was not reported, logs: %s", crash.Value, logs.String())
	}
}

func TestA2AUsesInferenceAdmissionAndPerimeter(t *testing.T) {
	management := concurrency.NewPool(1)
	occupied := management.AcquirePermit()
	defer occupied.Release()
	inference := concurrency.NewPool(1)
	public := &concurrency.Public{Inference: inference, Management: management, InferenceEnabled: true, Reject: rejectPublic}
	handler := Perimeter("https://example.invalid", public.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })))
	for path, method := range map[string]string{"/a2a/agent": http.MethodPost, "/a2a/agent/.well-known/agent-card.json": http.MethodGet} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
		if recorder.Code != http.StatusOK || recorder.Header().Get("Cross-Origin-Resource-Policy") != "" || recorder.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("A2A %s status=%d headers=%v", path, recorder.Code, recorder.Header())
		}
	}
	publicGateway := http.NewServeMux()
	publicGateway.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("console")) })
	reservePublicPaths(publicGateway, Gateway)
	unknown := httptest.NewRecorder()
	publicGateway.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/a2a/missing", nil))
	if unknown.Code != http.StatusNotFound || unknown.Body.String() == "console" {
		t.Fatal("unknown A2A endpoint reached the console")
	}

	managementResponse := httptest.NewRecorder()
	handler.ServeHTTP(managementResponse, httptest.NewRequest(http.MethodGet, "/api/v1/a2a-tasks", nil))
	if managementResponse.Code != http.StatusServiceUnavailable {
		t.Fatal("operator A2A tasks bypassed the occupied management pool")
	}
	busyInference := inference.AcquirePermit()
	defer busyInference.Release()
	inferenceResponse := httptest.NewRecorder()
	handler.ServeHTTP(inferenceResponse, httptest.NewRequest(http.MethodPost, "/a2a/agent", nil))
	if inferenceResponse.Code != http.StatusServiceUnavailable {
		t.Fatal("A2A bypassed the occupied inference pool")
	}
	filtered := managementNetwork([]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for path, want := range map[string]int{"/a2a/agent": http.StatusOK, "/api/v1/a2a-tasks": http.StatusForbidden} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, nil)
		request.RemoteAddr = "198.51.100.1:1234"
		filtered.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("network filter %s status=%d, want %d", path, response.Code, want)
		}
	}
}

func TestOverloadedMediaRequestsKeepTheirOperations(t *testing.T) {
	t.Parallel()
	pool := concurrency.NewPool(1)
	permit := pool.AcquirePermit()
	defer permit.Release()
	metrics := telemetry.NewBusinessMetrics(32, nil)
	mux := http.NewServeMux()
	media.Register(media.Dependencies{}, nil, mux, &media.Deps{}, nil, nil)
	process := running{foundation: foundation{config: Config{Mode: Gateway}, core: runtimeCore{business: metrics}, public: mux}}
	public := concurrency.Public{Inference: pool, InferenceEnabled: true, Reject: process.rejectOverload}
	handler := public.Wrap(mux)
	for path, method := range map[string]string{"/v1/audio/speech": http.MethodPost, "/v1/videos/job/content": http.MethodGet} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") == "" {
			t.Fatalf("%s refused with HTTP %d and headers %v", path, response.Code, response.Header())
		}
	}
	const expected = `# HELP olp_requests_total Completed gateway requests.
# TYPE olp_requests_total counter
olp_requests_total{error_kind="limit",operation="speech",route="",status_class="5xx"} 1
olp_requests_total{error_kind="limit",operation="video_content",route="",status_class="5xx"} 1
`
	if err := testutil.CollectAndCompare(metrics, strings.NewReader(expected), "olp_requests_total"); err != nil {
		t.Fatal(err)
	}
}

func TestAccountedDoesNotMutateAdmissionTemplate(t *testing.T) {
	t.Parallel()
	shared := &sharedLimits{}
	accounting := &delivery.Delivery{}
	admission := newAdmission(gatewayInputs{shared: shared, accounting: accounting, log: slog.New(slog.DiscardHandler)}, nil)
	if admission.CostAccountingReady == nil ||
		admission.PendingCostAccountingReady == nil ||
		admission.PendingCostOwnersReady == nil ||
		admission.PendingTokenAccountingReady == nil ||
		admission.PendingTokenOwnersReady == nil {
		t.Fatal("newAdmission did not wire accounting readiness checks")
	}

	plain := quota.NewAdmission(nil, nil, nil, slog.New(slog.DiscardHandler))
	f := foundation{stores: datastores{shared: shared}}
	out := f.accounted(kernel.Options{Admission: plain}, accounting)
	if out.Debits == nil || out.Sink == nil {
		t.Fatalf("accounted did not wire debits/sink: %+v", out)
	}
	if plain.CostAccountingReady != nil ||
		plain.PendingCostAccountingReady != nil ||
		plain.PendingCostOwnersReady != nil ||
		plain.PendingTokenAccountingReady != nil ||
		plain.PendingTokenOwnersReady != nil {
		t.Fatal("accounted mutated template Admission callbacks in place")
	}
}

func TestSCIMPerimeterUsesAPISecurityHeaders(t *testing.T) {
	t.Parallel()
	handler := Perimeter("https://example.invalid", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/scim/v2/Users", nil))
	h := recorder.Header()
	if h.Get("Cache-Control") != "no-store" ||
		h.Get("Referrer-Policy") != "no-referrer" ||
		h.Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		h.Get("X-Frame-Options") != "DENY" ||
		h.Get("Content-Security-Policy") != "default-src 'none'; frame-ancestors 'none'" ||
		h.Get("Permissions-Policy") != "" {
		t.Fatalf("unexpected SCIM perimeter headers: %v", h)
	}
}

func TestHealthProbeSurfacesReadinessProblem(t *testing.T) {
	t.Parallel()
	t.Run("problem response includes code and detail", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"type":"https://openllmproxy.dev/problems/runtime_generation_unavailable","detail":"No published runtime generation is installed."}`))
		}))
		defer server.Close()
		addr := strings.TrimPrefix(server.URL, "http://")
		err := healthProbeWithEnv(t.Context(), func(name string) string {
			if name == "OLP_OBSERVABILITY_LISTEN_ADDR" {
				return addr
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), "runtime_generation_unavailable") || !strings.Contains(err.Error(), "No published runtime generation is installed.") {
			t.Fatalf("healthProbe error = %v", err)
		}
	})

	t.Run("non-problem response falls back to status code", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("service unavailable"))
		}))
		defer server.Close()
		addr := strings.TrimPrefix(server.URL, "http://")
		err := healthProbeWithEnv(t.Context(), func(name string) string {
			if name == "OLP_OBSERVABILITY_LISTEN_ADDR" {
				return addr
			}
			return ""
		})
		if err == nil || err.Error() != "readiness probe returned 503" {
			t.Fatalf("healthProbe error = %v, want status-only message", err)
		}
	})
}

func TestDoctorSkipConsoleBehavior(t *testing.T) {
	t.Parallel()
	if err := run(t.Context(), []string{"doctor", "--skip-console", "--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("doctor --skip-console --help: %v, want flag.ErrHelp", err)
	}
	cfg := Config{
		HTTP:  HTTPConfig{ConsoleDir: t.TempDir()},
		Media: MediaConfig{SpoolDir: t.TempDir(), SpoolCapacityBytes: staging.DefaultCapacityBytes},
	}
	if err := inspectDoctor(t.Context(), cfg, false, map[string]any{}); err == nil || err.Error() != "console index.html is unavailable" {
		t.Fatalf("inspectDoctor(skipConsole=false) = %v, want console index.html is unavailable", err)
	}
	report := map[string]any{}
	if err := inspectDoctor(t.Context(), cfg, true, report); err != nil {
		t.Fatalf("inspectDoctor(skipConsole=true) = %v, want nil", err)
	}
	if report["reference_catalog"] == nil || report["plugin_index"] == nil {
		t.Fatalf("inspectDoctor(skipConsole=true) omitted catalog metadata: %v", report)
	}
}

func TestMountedGatewayRefusesStoredAgentCredential(t *testing.T) {
	t.Parallel()
	gateway := foundation{config: Config{Mode: Gateway}}
	definition := agent.Definition{CredentialID: new("stored")}
	_, err := gateway.agentPlane().peers.Card(t.Context(), definition)
	if !errors.Is(err, agents.ErrCredential) {
		t.Fatalf("stored credential on a mounted gateway: %v", err)
	}
}
