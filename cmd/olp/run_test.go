package main

import (
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/staging"
)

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
		}, false)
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
		}, false)
		if err == nil || err.Error() != "readiness probe returned 503" {
			t.Fatalf("healthProbe error = %v, want status-only message", err)
		}
	})
}

func TestDoctorSkipConsoleBehavior(t *testing.T) {
	t.Parallel()
	if err := runWithIO(t.Context(), []string{"doctor", "--skip-console", "--help"}, os.Getenv, io.Discard, io.Discard); !errors.Is(err, flag.ErrHelp) {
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

func TestProbeCanCheckLivenessBeforePublication(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/live" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	address := func(string) string { return strings.TrimPrefix(server.URL, "http://") }
	if err := healthProbeWithEnv(t.Context(), address, true); err != nil {
		t.Fatal(err)
	}
	if err := healthProbeWithEnv(t.Context(), address, false); err == nil {
		t.Fatal("gateway was ready before publication")
	}
}
