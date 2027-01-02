package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/identity"
	"github.com/tyk-swe/olp/internal/providers/catalog"
)

func TestProbeCodeModeHealthyAndDriftedStubServers(t *testing.T) {
	t.Parallel()

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/codex/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":         srvURL + "/codex",
				"token_endpoint": srvURL + "/codex/oauth/token",
			})
		case "/antigravity/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":            srvURL + "/antigravity",
				"token_endpoint":    srvURL + "/antigravity/wrong-token",
				"userinfo_endpoint": srvURL + "/antigravity/userinfo",
			})
		case "/claude/profile":
			w.WriteHeader(http.StatusUnauthorized)
		case "/claude/token":
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "/plan/ok":
			w.WriteHeader(http.StatusUnauthorized)
		case "/plan/moved":
			w.WriteHeader(http.StatusNotFound)
		case "/anthropic/models":
			if r.Header.Get("X-Api-Key") != "anth-test-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			betas := r.Header.Get("Anthropic-Beta")
			if strings.Contains(betas, "retired-beta-2025-01-01") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"unexpected value ` + "`retired-beta-2025-01-01`" + ` for the ` + "`anthropic-beta`" + ` header"}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := codeModeConfig{
		OAuthTargets: []oauthProbeTarget{
			{
				Name:           "codex-oauth-discovery",
				Method:         http.MethodGet,
				URL:            srv.URL + "/codex/.well-known/openid-configuration",
				Discovery:      true,
				ExpectedIssuer: srv.URL + "/codex",
			},
			{
				Name:             "antigravity-oauth-discovery",
				Method:           http.MethodGet,
				URL:              srv.URL + "/antigravity/.well-known/openid-configuration",
				Discovery:        true,
				ExpectedIssuer:   srv.URL + "/antigravity",
				ExpectedTokenURL: srv.URL + "/antigravity/token",
				ExpectedUserInfo: srv.URL + "/antigravity/userinfo",
			},
			{
				Name:            "claude-oauth-profile",
				Method:          http.MethodGet,
				URL:             srv.URL + "/claude/profile",
				AllowedStatuses: []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden},
			},
			{
				Name:            "claude-oauth-token",
				Method:          http.MethodHead,
				URL:             srv.URL + "/claude/token",
				AllowedStatuses: []int{http.StatusOK, http.StatusMethodNotAllowed},
			},
		},
		PlanTargets: []planProbeTarget{
			{Profile: "opencode-go", Upstream: srv.URL + "/plan/ok"},
			{Profile: "kimi-code", Upstream: srv.URL + "/plan/moved"},
		},
		AnthropicModelsURL: srv.URL + "/anthropic/models?limit=1",
		ManagedBetas:       []string{"oauth-2025-04-20", "retired-beta-2025-01-01"},
	}

	report := probeCodeMode(context.Background(), srv.Client(), cfg, func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "anth-test-key"
		}
		return ""
	})
	if !report.HasDrift() {
		t.Fatal("expected codeModeReport.HasDrift() to be true")
	}

	// Verify OAuth probe results.
	if !report.OAuth[0].OK {
		t.Fatalf("codex discovery should be OK, got %+v", report.OAuth[0])
	}
	if report.OAuth[1].OK || !strings.Contains(report.OAuth[1].Detail, "token_endpoint=") {
		t.Fatalf("antigravity discovery should flag token_endpoint mismatch, got %+v", report.OAuth[1])
	}
	if !report.OAuth[2].OK || !report.OAuth[3].OK {
		t.Fatalf("claude OAuth endpoints should be OK, got %+v %+v", report.OAuth[2], report.OAuth[3])
	}

	// Verify coding-plan probe results.
	if !report.CodingPlans[0].OK {
		t.Fatalf("opencode-go plan should be OK, got %+v", report.CodingPlans[0])
	}
	if report.CodingPlans[1].OK || report.CodingPlans[1].Status != http.StatusNotFound {
		t.Fatalf("kimi-code plan should fail with 404, got %+v", report.CodingPlans[1])
	}

	// Verify managed Anthropic beta probe results.
	if !report.AnthropicBetas.Checked {
		t.Fatal("expected AnthropicBetas.Checked = true")
	}
	if !slices.Equal(report.AnthropicBetas.Refused, []string{"retired-beta-2025-01-01"}) {
		t.Fatalf("AnthropicBetas.Refused = %v, want [retired-beta-2025-01-01]", report.AnthropicBetas.Refused)
	}
	if report.AnthropicBetas.Error != "" {
		t.Fatalf("unexpected AnthropicBetas.Error = %q", report.AnthropicBetas.Error)
	}

	// Verify Markdown rendering integrates seamlessly with catalog report.
	c := &catalog.Catalog{PublishedAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	dr := compareCatalog(c, nil, c.PublishedAt)
	dr.CodeMode = report
	md := dr.Markdown(c, c.PublishedAt)
	for _, want := range []string{
		"## Code-mode drift",
		"### OAuth discovery and metadata endpoints",
		"antigravity-oauth-discovery",
		"token_endpoint=",
		"### Coding-plan upstream hosts",
		"kimi-code",
		"unexpected HTTP 404",
		"### Managed Anthropic beta tokens",
		"internal/code/cloak/claude_betas.go",
		"`retired-beta-2025-01-01`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown missing %q:\n%s", want, md)
		}
	}
}

func TestProbeCodeModeSkipsAnthropicBetasWithoutKey(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := codeModeConfig{
		OAuthTargets: []oauthProbeTarget{
			{
				Name:            "claude-oauth-profile",
				Method:          http.MethodGet,
				URL:             srv.URL + "/profile",
				AllowedStatuses: []int{http.StatusOK},
			},
		},
		PlanTargets: []planProbeTarget{
			{Profile: "opencode-go", Upstream: srv.URL + "/plan"},
		},
		AnthropicModelsURL: srv.URL + "/anthropic/models?limit=1",
		ManagedBetas:       cloak.ManagedClaudeBetas(),
	}

	report := probeCodeMode(context.Background(), srv.Client(), cfg, func(string) string { return "" })
	if report.HasDrift() {
		t.Fatalf("expected no drift when probes pass and ANTHROPIC_API_KEY is absent, got %+v", report)
	}
	if report.AnthropicBetas.Checked {
		t.Fatal("expected AnthropicBetas.Checked = false without ANTHROPIC_API_KEY")
	}
	if report.AnthropicBetas.Total != len(cloak.ManagedClaudeBetas()) {
		t.Fatalf("AnthropicBetas.Total = %d, want %d", report.AnthropicBetas.Total, len(cloak.ManagedClaudeBetas()))
	}

	var out strings.Builder
	report.writeMarkdown(&out)
	md := out.String()
	for _, want := range []string{
		"All 1 code-mode OAuth endpoints passed read-only checks.",
		"All 1 coding-plan upstream hosts passed read-only health probes.",
		"Not checked (`ANTHROPIC_API_KEY` not set)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown missing %q:\n%s", want, md)
		}
	}
}

func TestRunWithProbesIncludesCodeModeSectionAndRespectsSkipFlag(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	codeModeCalled := false
	err := runWithProbes(
		context.Background(),
		[]string{"-allow-no-keys"},
		func(string) string { return "" },
		func(context.Context, listing, string) ([]string, error) { return nil, nil },
		func(context.Context, func(string) string) *codeModeReport {
			codeModeCalled = true
			return &codeModeReport{}
		},
		&stdout,
		&stderr,
	)
	if err != nil {
		t.Fatalf("runWithProbes error: %v", err)
	}
	if !codeModeCalled {
		t.Fatal("expected code-mode prober to run")
	}
	if !strings.Contains(stdout.String(), "## Code-mode drift") {
		t.Fatalf("expected Code-mode drift section in stdout:\n%s", stdout.String())
	}

	stdout.Reset()
	codeModeCalled = false
	err = runWithProbes(
		context.Background(),
		[]string{"-allow-no-keys", "-skip-code-mode"},
		func(string) string { return "" },
		func(context.Context, listing, string) ([]string, error) { return nil, nil },
		func(context.Context, func(string) string) *codeModeReport {
			codeModeCalled = true
			return &codeModeReport{}
		},
		&stdout,
		&stderr,
	)
	if err != nil {
		t.Fatalf("runWithProbes(-skip-code-mode) error: %v", err)
	}
	if codeModeCalled {
		t.Fatal("expected code-mode prober not to run with -skip-code-mode")
	}
	if strings.Contains(stdout.String(), "## Code-mode drift") {
		t.Fatalf("unexpected Code-mode drift section with -skip-code-mode:\n%s", stdout.String())
	}
}

func TestAnthropicBetaProbeDetectsMoreThanEightIncrementalRefusals(t *testing.T) {
	t.Parallel()

	refusedSet := make([]string, 12)
	for i := range refusedSet {
		refusedSet[i] = fmt.Sprintf("retired-beta-%02d-2025-01-01", i+1)
	}
	keptSet := []string{"kept-beta-01-2026-01-01", "kept-beta-02-2026-01-01", "kept-beta-03-2026-01-01"}
	allBetas := append(slices.Clone(refusedSet), keptSet...)

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		betas := strings.Split(r.Header.Get("Anthropic-Beta"), ",")
		for _, tok := range refusedSet {
			if slices.Contains(betas, tok) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":{"message":"unexpected value `+"`%s`"+` for the `+"`anthropic-beta`"+` header"}}`, tok)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	cfg := codeModeConfig{
		AnthropicModelsURL: srv.URL + "/v1/models?limit=1",
		ManagedBetas:       allBetas,
	}
	report := probeCodeMode(context.Background(), srv.Client(), cfg, func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "test-key"
		}
		return ""
	})

	if requests != len(refusedSet)+1 {
		t.Fatalf("requests = %d, want %d", requests, len(refusedSet)+1)
	}
	if !report.AnthropicBetas.Checked || !report.AnthropicBetas.Completed {
		t.Fatalf("expected Checked=true Completed=true, got %+v", report.AnthropicBetas)
	}
	if report.AnthropicBetas.Error != "" {
		t.Fatalf("unexpected Error = %q", report.AnthropicBetas.Error)
	}
	if len(report.AnthropicBetas.Unverified) != 0 {
		t.Fatalf("expected empty Unverified, got %v", report.AnthropicBetas.Unverified)
	}
	if !slices.Equal(report.AnthropicBetas.Refused, refusedSet) {
		t.Fatalf("Refused = %v, want %v", report.AnthropicBetas.Refused, refusedSet)
	}
	if !report.HasDrift() {
		t.Fatal("expected HasDrift() = true when betas are refused")
	}
}

func TestAnthropicBetaProbeIncompleteAndNonProgressingReportErrorAndWarning(t *testing.T) {
	t.Parallel()

	t.Run("non-progressing 400", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unexpected value ` + "`unrelated-token-2025-01-01`" + ` for the ` + "`anthropic-beta`" + ` header"}}`))
		}))
		defer srv.Close()

		cfg := codeModeConfig{
			AnthropicModelsURL: srv.URL + "/v1/models",
			ManagedBetas:       []string{"alpha-2026-01-01", "beta-2026-01-01"},
		}
		report := probeCodeMode(context.Background(), srv.Client(), cfg, func(string) string { return "test-key" })
		if report.AnthropicBetas.Completed {
			t.Fatalf("expected Completed=false, got %+v", report.AnthropicBetas)
		}
		if report.AnthropicBetas.Error == "" || !strings.Contains(report.AnthropicBetas.Error, "stopped making progress") {
			t.Fatalf("expected non-progress error, got %q", report.AnthropicBetas.Error)
		}
		if !slices.Equal(report.AnthropicBetas.Unverified, []string{"alpha-2026-01-01", "beta-2026-01-01"}) {
			t.Fatalf("Unverified = %v, want [alpha-2026-01-01 beta-2026-01-01]", report.AnthropicBetas.Unverified)
		}
		if !report.HasDrift() {
			t.Fatal("expected HasDrift() = true")
		}
		var out strings.Builder
		report.writeMarkdown(&out)
		md := out.String()
		for _, want := range []string{"**warning**:", "stopped making progress", "**unverified**:", "`alpha-2026-01-01`"} {
			if !strings.Contains(md, want) {
				t.Errorf("Markdown missing %q:\n%s", want, md)
			}
		}
	})

	t.Run("truncated iteration budget", func(t *testing.T) {
		t.Parallel()

		betas := []string{"tok-1-2025-01-01", "tok-2-2025-01-01", "tok-3-2025-01-01", "tok-4-2025-01-01"}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent := strings.Split(r.Header.Get("Anthropic-Beta"), ",")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"unexpected value `+"`%s`"+` for the `+"`anthropic-beta`"+` header"}}`, sent[0])
		}))
		defer srv.Close()

		cfg := codeModeConfig{
			AnthropicModelsURL:     srv.URL + "/v1/models",
			ManagedBetas:           betas,
			MaxBetaProbeIterations: 2,
		}
		report := probeCodeMode(context.Background(), srv.Client(), cfg, func(string) string { return "test-key" })
		if report.AnthropicBetas.Completed {
			t.Fatalf("expected Completed=false, got %+v", report.AnthropicBetas)
		}
		if !strings.Contains(report.AnthropicBetas.Error, "truncated") {
			t.Fatalf("expected truncation error, got %q", report.AnthropicBetas.Error)
		}
		if !slices.Equal(report.AnthropicBetas.Unverified, []string{"tok-3-2025-01-01", "tok-4-2025-01-01"}) {
			t.Fatalf("Unverified = %v, want [tok-3-2025-01-01 tok-4-2025-01-01]", report.AnthropicBetas.Unverified)
		}
		if !report.HasDrift() {
			t.Fatal("expected HasDrift() = true")
		}
		var out strings.Builder
		report.writeMarkdown(&out)
		md := out.String()
		for _, want := range []string{"**warning**:", "truncated", "**unverified**:", "`tok-3-2025-01-01`"} {
			if !strings.Contains(md, want) {
				t.Errorf("Markdown missing %q:\n%s", want, md)
			}
		}
	})
}

func TestCodexOAuthDiscoveryEnforcesExpectedTokenURL(t *testing.T) {
	t.Parallel()

	defaultCfg := defaultCodeModeConfig()
	foundCodex := false
	for _, target := range defaultCfg.OAuthTargets {
		if target.Name == "codex-oauth-discovery" {
			foundCodex = true
			wantTokenURL := codex.Issuer + "/oauth/token"
			if target.ExpectedTokenURL != wantTokenURL {
				t.Fatalf("default codex-oauth-discovery ExpectedTokenURL = %q, want %q", target.ExpectedTokenURL, wantTokenURL)
			}
		}
	}
	if !foundCodex {
		t.Fatal("defaultCodeModeConfig missing codex-oauth-discovery")
	}

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":         srvURL,
			"token_endpoint": srvURL + "/v2/oauth/token",
		})
	}))
	defer srv.Close()
	srvURL = srv.URL

	cfg := codeModeConfig{
		OAuthTargets: []oauthProbeTarget{
			{
				Name:             "codex-oauth-discovery",
				Method:           http.MethodGet,
				URL:              srv.URL + "/.well-known/openid-configuration",
				Discovery:        true,
				ExpectedIssuer:   srv.URL,
				ExpectedTokenURL: srv.URL + "/oauth/token",
			},
		},
	}
	report := probeCodeMode(context.Background(), srv.Client(), cfg, nil)
	if !report.HasDrift() {
		t.Fatal("expected HasDrift() = true on drifted Codex token_endpoint")
	}
	if report.OAuth[0].OK || !strings.Contains(report.OAuth[0].Detail, "token_endpoint=") {
		t.Fatalf("expected token_endpoint mismatch finding, got %+v", report.OAuth[0])
	}
}

func TestCodeModeInferenceAndDeviceAuthEndpointProbes(t *testing.T) {
	t.Parallel()

	defaultCfg := defaultCodeModeConfig()
	gotTargets := make(map[string]string, len(defaultCfg.EndpointTargets))
	for _, target := range defaultCfg.EndpointTargets {
		gotTargets[target.Name] = target.URL
	}
	for name, wantPrefix := range map[string]string{
		"codex-upstream":               codex.Upstream,
		"codex-deviceauth-usercode":    codex.Issuer + "/api/accounts/deviceauth/usercode",
		"codex-deviceauth-token":       codex.Issuer + "/api/accounts/deviceauth/token",
		"antigravity-upstream":         antigravity.Upstream,
		"antigravity-project-endpoint": antigravity.ProjectEndpoint,
	} {
		gotURL, ok := gotTargets[name]
		if !ok {
			t.Fatalf("defaultCodeModeConfig missing endpoint target %q", name)
		}
		if !strings.HasPrefix(gotURL, wantPrefix) {
			t.Errorf("endpoint target %q URL = %q, want prefix %q", name, gotURL, wantPrefix)
		}
	}

	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/codex/responses", "/v1internal:generateContent", "/v1internal:loadCodeAssist":
			w.WriteHeader(http.StatusUnauthorized)
		case "/api/accounts/deviceauth/usercode", "/api/accounts/deviceauth/token":
			w.WriteHeader(http.StatusMethodNotAllowed)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer healthySrv.Close()

	healthyCfg := codeModeConfig{
		EndpointTargets: []endpointProbeTarget{
			{Name: "codex-upstream", Method: http.MethodHead, URL: healthySrv.URL + "/backend-api/codex/responses"},
			{Name: "codex-deviceauth-usercode", Method: http.MethodHead, URL: healthySrv.URL + "/api/accounts/deviceauth/usercode"},
			{Name: "codex-deviceauth-token", Method: http.MethodHead, URL: healthySrv.URL + "/api/accounts/deviceauth/token"},
			{Name: "antigravity-upstream", Method: http.MethodHead, URL: healthySrv.URL + "/v1internal:generateContent"},
			{Name: "antigravity-project-endpoint", Method: http.MethodHead, URL: healthySrv.URL + "/v1internal:loadCodeAssist"},
		},
	}
	healthyReport := probeCodeMode(context.Background(), healthySrv.Client(), healthyCfg, nil)
	if healthyReport.HasDrift() {
		t.Fatalf("expected no drift for healthy endpoints, got %+v", healthyReport.Endpoints)
	}
	var healthyMD strings.Builder
	healthyReport.writeMarkdown(&healthyMD)
	if !strings.Contains(healthyMD.String(), "### Code-mode inference and device-auth endpoints") ||
		!strings.Contains(healthyMD.String(), "All 5 code-mode inference and device-auth endpoints passed read-only checks.") {
		t.Fatalf("unexpected healthy Markdown:\n%s", healthyMD.String())
	}

	driftedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/codex/responses":
			w.Header().Set("Location", "https://moved.example.com/codex")
			w.WriteHeader(http.StatusFound)
		case "/api/accounts/deviceauth/usercode":
			w.WriteHeader(http.StatusNotFound)
		case "/api/accounts/deviceauth/token":
			w.WriteHeader(http.StatusInternalServerError)
		case "/v1internal:generateContent":
			w.WriteHeader(http.StatusNotFound)
		case "/v1internal:loadCodeAssist":
			w.WriteHeader(http.StatusGone)
		}
	}))
	defer driftedSrv.Close()

	driftedCfg := codeModeConfig{
		EndpointTargets: []endpointProbeTarget{
			{Name: "codex-upstream", Method: http.MethodHead, URL: driftedSrv.URL + "/backend-api/codex/responses"},
			{Name: "codex-deviceauth-usercode", Method: http.MethodHead, URL: driftedSrv.URL + "/api/accounts/deviceauth/usercode"},
			{Name: "codex-deviceauth-token", Method: http.MethodHead, URL: driftedSrv.URL + "/api/accounts/deviceauth/token"},
			{Name: "antigravity-upstream", Method: http.MethodHead, URL: driftedSrv.URL + "/v1internal:generateContent"},
			{Name: "antigravity-project-endpoint", Method: http.MethodHead, URL: driftedSrv.URL + "/v1internal:loadCodeAssist"},
		},
	}
	driftedReport := probeCodeMode(context.Background(), driftedSrv.Client(), driftedCfg, nil)
	if !driftedReport.HasDrift() {
		t.Fatal("expected HasDrift() = true for drifted endpoints")
	}
	for _, f := range driftedReport.Endpoints {
		if f.OK {
			t.Errorf("expected endpoint %s to fail, got OK", f.Name)
		}
	}
	if !strings.Contains(driftedReport.Endpoints[0].Detail, "cross-origin redirect") {
		t.Fatalf("expected cross-origin redirect detail for codex-upstream, got %+v", driftedReport.Endpoints[0])
	}
	var driftedMD strings.Builder
	driftedReport.writeMarkdown(&driftedMD)
	for _, want := range []string{
		"### Code-mode inference and device-auth endpoints",
		"codex-upstream",
		"cross-origin redirect",
		"codex-deviceauth-usercode",
		"antigravity-project-endpoint",
	} {
		if !strings.Contains(driftedMD.String(), want) {
			t.Errorf("drifted Markdown missing %q:\n%s", want, driftedMD.String())
		}
	}
}

func TestCodingPlanProbeHardeningRedirectsPathsAndStatuses(t *testing.T) {
	t.Parallel()

	defaultCfg := defaultCodeModeConfig()
	if len(defaultCfg.PlanTargets) != 10 {
		t.Fatalf("defaultCodeModeConfig PlanTargets = %d, want 10", len(defaultCfg.PlanTargets))
	}
	for _, target := range defaultCfg.PlanTargets {
		if strings.TrimSpace(target.Path) == "" {
			t.Errorf("coding plan %s missing representative inference Path", target.Profile)
		}
		for _, status := range target.AllowedStatuses {
			if status >= 300 && status < 400 {
				t.Errorf("coding plan %s should not allow 3xx status %d", target.Profile, status)
			}
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok/v1/chat/completions":
			w.WriteHeader(http.StatusUnauthorized)
		case "/cross-origin/v1/chat/completions":
			w.Header().Set("Location", "https://marketing.example.com/login")
			w.WriteHeader(http.StatusFound)
		case "/same-origin/v1/chat/completions":
			w.Header().Set("Location", "/v2/chat/completions")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/unexpected-200/v1/chat/completions":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	narrow := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed}
	cfg := codeModeConfig{
		PlanTargets: []planProbeTarget{
			{Profile: "healthy-plan", Upstream: srv.URL + "/ok", Path: "v1/chat/completions", AllowedStatuses: narrow},
			{Profile: "cross-origin-plan", Upstream: srv.URL + "/cross-origin", Path: "v1/chat/completions", AllowedStatuses: narrow},
			{Profile: "same-origin-redirect-plan", Upstream: srv.URL + "/same-origin", Path: "v1/chat/completions", AllowedStatuses: narrow},
			{Profile: "unexpected-200-plan", Upstream: srv.URL + "/unexpected-200", Path: "v1/chat/completions", AllowedStatuses: narrow},
		},
	}
	report := probeCodeMode(context.Background(), srv.Client(), cfg, nil)
	if !report.HasDrift() {
		t.Fatal("expected HasDrift() = true")
	}
	if !report.CodingPlans[0].OK || !strings.HasSuffix(report.CodingPlans[0].URL, "/ok/v1/chat/completions") {
		t.Fatalf("healthy-plan should pass on inference path, got %+v", report.CodingPlans[0])
	}
	if report.CodingPlans[1].OK || !strings.Contains(report.CodingPlans[1].Detail, "cross-origin redirect") || !strings.Contains(report.CodingPlans[1].Detail, "https://marketing.example.com/login") {
		t.Fatalf("cross-origin-plan should fail with cross-origin redirect and Location, got %+v", report.CodingPlans[1])
	}
	if report.CodingPlans[2].OK || !strings.Contains(report.CodingPlans[2].Detail, "unexpected redirect") || !strings.Contains(report.CodingPlans[2].Detail, "/v2/chat/completions") {
		t.Fatalf("same-origin-redirect-plan should fail with unexpected redirect and Location, got %+v", report.CodingPlans[2])
	}
	if report.CodingPlans[3].OK || !strings.Contains(report.CodingPlans[3].Detail, "unexpected HTTP 200") {
		t.Fatalf("unexpected-200-plan should fail with narrowed statuses, got %+v", report.CodingPlans[3])
	}
}

func TestClientVersionDriftAndStalenessCheck(t *testing.T) {
	t.Parallel()

	// Verify repo's real manifests pass cleanly on current date.
	defaultCfg := defaultCodeModeConfig()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	findings := runClientVersionChecks(defaultCfg.NPMManifestPath, defaultCfg.NonNPMManifestPath, now)
	if len(findings) != 5 {
		t.Fatalf("expected 5 client version checks, got %d: %+v", len(findings), findings)
	}
	for _, f := range findings {
		if !f.OK {
			t.Errorf("expected repo client version check %s to pass, got %+v", f.Name, f)
		}
	}

	// Verify drift and staleness detection with temporary manifests.
	tmp := t.TempDir()
	npmPath := filepath.Join(tmp, "package.json")
	nonNPMPath := filepath.Join(tmp, "non-npm-clients.json")
	if err := os.WriteFile(npmPath, []byte(`{
		"dependencies": {
			"@anthropic-ai/claude-code": "`+identity.ClaudeCLIVersion+`",
			"@openai/codex": "0.0.1",
			"opencode-ai": "`+identity.OpenCodeVersion+`"
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonNPMPath, []byte(`{
		"clients": {
			"antigravity": {
				"version": "`+identity.AntigravityVersion+`",
				"changelist": "000000",
				"verified_at": "2026-01-01"
			},
			"kimi-code-cli": {
				"version": "`+identity.KimiClientVersion+`",
				"verified_at": "2027-01-01"
			}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	report := probeCodeMode(context.Background(), nil, codeModeConfig{
		NPMManifestPath:    npmPath,
		NonNPMManifestPath: nonNPMPath,
		Now:                now,
	}, nil)
	if !report.HasDrift() {
		t.Fatal("expected HasDrift() = true on drifted/stale client versions")
	}
	var out strings.Builder
	report.writeMarkdown(&out)
	md := out.String()
	for _, want := range []string{
		"### Client identity versions",
		"@openai/codex",
		"antigravity",
		"changelist=",
		"older than 90 days",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown missing %q:\n%s", want, md)
		}
	}
}
