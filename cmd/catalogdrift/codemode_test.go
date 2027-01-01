package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/cloak"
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
