package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/identity"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

const (
	maxProbeBodyBytes            = 1 << 20
	anthropicAPIVersion          = "2023-06-01"
	claudeBetasSourcePath        = "internal/code/cloak/claude_betas.go"
	npmClientsManifestRelPath    = "tests/qualification/clients/package.json"
	nonNPMClientsManifestRelPath = "tests/qualification/clients/non-npm-clients.json"
)

var (
	defaultInferenceAllowedStatuses = []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusMethodNotAllowed,
	}
	fallbackPlanAllowedStatuses = []int{
		http.StatusOK,
		http.StatusNoContent,
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusMethodNotAllowed,
	}
)

type oauthProbeTarget struct {
	Name             string
	Method           string
	URL              string
	Discovery        bool
	ExpectedIssuer   string
	ExpectedTokenURL string
	ExpectedUserInfo string
	AllowedStatuses  []int
}

type endpointProbeTarget struct {
	Name            string
	Method          string
	URL             string
	AllowedStatuses []int
}

type planProbeTarget struct {
	Profile         string
	Upstream        string
	Path            string
	Method          string
	AllowedStatuses []int
}

type codeModeConfig struct {
	OAuthTargets           []oauthProbeTarget
	EndpointTargets        []endpointProbeTarget
	PlanTargets            []planProbeTarget
	AnthropicModelsURL     string
	ManagedBetas           []string
	MaxBetaProbeIterations int
	NPMManifestPath        string
	NonNPMManifestPath     string
	Now                    time.Time
}

type probeFinding struct {
	Name   string
	URL    string
	OK     bool
	Status int
	Detail string
}

type betaProbeReport struct {
	Checked    bool
	Completed  bool
	Total      int
	Refused    []string
	Unverified []string
	Error      string
}

type codeModeReport struct {
	OAuth          []probeFinding
	Endpoints      []probeFinding
	CodingPlans    []probeFinding
	ClientVersions []probeFinding
	AnthropicBetas betaProbeReport
}

func resolveRepoPath(rel string) string {
	if _, err := os.Stat(rel); err == nil {
		return rel
	}
	dir, err := os.Getwd()
	if err != nil {
		return rel
	}
	for {
		candidate := filepath.Join(dir, rel)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return rel
		}
		dir = parent
	}
}

func defaultCodeModeConfig() codeModeConfig {
	anthropicModelsURL := "https://api.anthropic.com/v1/models?limit=1"
	if contract, ok := vendors.Lookup("anthropic"); ok && contract.Endpoint != "" {
		anthropicModelsURL = strings.TrimRight(contract.Endpoint, "/") + "/models?limit=1"
	}
	codexIssuer := strings.TrimRight(codex.Issuer, "/")
	planAllowed := slices.Clone(defaultInferenceAllowedStatuses)
	endpointAllowed := slices.Clone(defaultInferenceAllowedStatuses)
	return codeModeConfig{
		OAuthTargets: []oauthProbeTarget{
			{
				Name:             "codex-oauth-discovery",
				Method:           http.MethodGet,
				URL:              codexIssuer + "/.well-known/openid-configuration",
				Discovery:        true,
				ExpectedIssuer:   codex.Issuer,
				ExpectedTokenURL: codexIssuer + "/oauth/token",
			},
			{
				Name:             "antigravity-oauth-discovery",
				Method:           http.MethodGet,
				URL:              strings.TrimRight(antigravity.Issuer, "/") + "/.well-known/openid-configuration",
				Discovery:        true,
				ExpectedIssuer:   antigravity.Issuer,
				ExpectedTokenURL: antigravity.TokenEndpoint,
				ExpectedUserInfo: antigravity.UserInfoEndpoint,
			},
			{
				Name:            "claude-oauth-profile",
				Method:          http.MethodGet,
				URL:             claude.ProfileURL,
				AllowedStatuses: []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden},
			},
			{
				Name:   "claude-oauth-token",
				Method: http.MethodHead,
				URL:    claude.TokenURL,
				AllowedStatuses: []int{
					http.StatusOK,
					http.StatusNoContent,
					http.StatusBadRequest,
					http.StatusUnauthorized,
					http.StatusForbidden,
					http.StatusMethodNotAllowed,
				},
			},
		},
		EndpointTargets: []endpointProbeTarget{
			{
				Name:            "codex-upstream",
				Method:          http.MethodHead,
				URL:             strings.TrimRight(codex.Upstream, "/") + "/responses",
				AllowedStatuses: endpointAllowed,
			},
			{
				Name:            "codex-deviceauth-usercode",
				Method:          http.MethodHead,
				URL:             codexIssuer + "/api/accounts/deviceauth/usercode",
				AllowedStatuses: endpointAllowed,
			},
			{
				Name:            "codex-deviceauth-token",
				Method:          http.MethodHead,
				URL:             codexIssuer + "/api/accounts/deviceauth/token",
				AllowedStatuses: endpointAllowed,
			},
			{
				Name:            "antigravity-upstream",
				Method:          http.MethodHead,
				URL:             strings.TrimRight(antigravity.Upstream, "/") + "/v1internal:generateContent",
				AllowedStatuses: endpointAllowed,
			},
			{
				Name:            "antigravity-project-endpoint",
				Method:          http.MethodHead,
				URL:             antigravity.ProjectEndpoint,
				AllowedStatuses: endpointAllowed,
			},
		},
		PlanTargets: []planProbeTarget{
			{Profile: plans.OpenCodeGoProfile, Upstream: plans.OpenCodeGoUpstream, Path: "chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.OpenDesignGoProfile, Upstream: plans.OpenDesignGoUpstream, Path: "v1/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.ZAIProfile, Upstream: plans.ZAIUpstream, Path: "coding/paas/v4/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.BigModelProfile, Upstream: plans.BigModelUpstream, Path: "coding/paas/v4/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.MiniMaxProfile, Upstream: plans.MiniMaxUpstream, Path: "anthropic/v1/messages", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.MiniMaxCNProfile, Upstream: plans.MiniMaxCNUpstream, Path: "anthropic/v1/messages", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.KimiProfile, Upstream: plans.KimiUpstream, Path: "v1/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.KimiCNProfile, Upstream: plans.KimiCNUpstream, Path: "v1/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.QwenTokenPlanProfile, Upstream: plans.QwenTokenPlanUpstream, Path: "compatible-mode/v1/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
			{Profile: plans.QwenTokenPlanCNProfile, Upstream: plans.QwenTokenPlanCNUpstream, Path: "compatible-mode/v1/chat/completions", Method: http.MethodHead, AllowedStatuses: planAllowed},
		},
		AnthropicModelsURL: anthropicModelsURL,
		ManagedBetas:       cloak.ManagedClaudeBetas(),
		NPMManifestPath:    resolveRepoPath(npmClientsManifestRelPath),
		NonNPMManifestPath: resolveRepoPath(nonNPMClientsManifestRelPath),
	}
}

func probeCodeMode(ctx context.Context, client *http.Client, cfg codeModeConfig, getenv func(string) string) *codeModeReport {
	if client == nil {
		client = http.DefaultClient
	}
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	report := &codeModeReport{
		OAuth:       make([]probeFinding, 0, len(cfg.OAuthTargets)),
		Endpoints:   make([]probeFinding, 0, len(cfg.EndpointTargets)),
		CodingPlans: make([]probeFinding, 0, len(cfg.PlanTargets)),
	}
	for _, target := range cfg.OAuthTargets {
		report.OAuth = append(report.OAuth, runOAuthProbe(ctx, client, target))
	}
	for _, target := range cfg.EndpointTargets {
		report.Endpoints = append(report.Endpoints, runEndpointProbe(ctx, client, target))
	}
	for _, target := range cfg.PlanTargets {
		report.CodingPlans = append(report.CodingPlans, runCodingPlanProbe(ctx, client, target))
	}
	if cfg.NPMManifestPath != "" || cfg.NonNPMManifestPath != "" {
		report.ClientVersions = runClientVersionChecks(cfg.NPMManifestPath, cfg.NonNPMManifestPath, now)
	}
	apiKey := ""
	if getenv != nil {
		apiKey = strings.TrimSpace(getenv("ANTHROPIC_API_KEY"))
	}
	report.AnthropicBetas = runAnthropicBetaProbe(ctx, client, cfg.AnthropicModelsURL, apiKey, cfg.ManagedBetas, cfg.MaxBetaProbeIterations)
	return report
}

func noRedirectClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}

func normalizedOrigin(u *url.URL) (scheme, host string) {
	scheme = strings.ToLower(u.Scheme)
	host = strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !((scheme == "https" && port == "443") || (scheme == "http" && port == "80")) {
		host = net.JoinHostPort(host, port)
	}
	return scheme, host
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	sA, hA := normalizedOrigin(a)
	sB, hB := normalizedOrigin(b)
	return sA == sB && hA == hB
}

func redirectFindingDetail(reqURL *url.URL, status int, location string) (string, bool) {
	if status < 300 || status >= 400 {
		return "", false
	}
	loc := strings.TrimSpace(location)
	if loc == "" {
		return fmt.Sprintf("unexpected HTTP %d redirect without Location", status), true
	}
	locURL, err := reqURL.Parse(loc)
	if err != nil {
		return fmt.Sprintf("unexpected redirect (HTTP %d) with invalid Location %q", status, loc), true
	}
	if !sameOrigin(reqURL, locURL) {
		return fmt.Sprintf("cross-origin redirect (HTTP %d) to %q", status, locURL.String()), true
	}
	return fmt.Sprintf("unexpected redirect (HTTP %d) to %q", status, locURL.String()), true
}

func runOAuthProbe(ctx context.Context, client *http.Client, target oauthProbeTarget) probeFinding {
	finding := probeFinding{Name: target.Name, URL: target.URL}
	method := target.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, target.URL, nil)
	if err != nil {
		finding.Detail = fmt.Sprintf("invalid request: %v", err)
		return finding
	}
	if target.Discovery {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		finding.Detail = fmt.Sprintf("request failed: %v", err)
		return finding
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes))
	if err != nil {
		finding.Status = resp.StatusCode
		finding.Detail = fmt.Sprintf("read body: %v", err)
		return finding
	}
	finding.Status = resp.StatusCode

	if target.Discovery {
		if resp.StatusCode != http.StatusOK {
			finding.Detail = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
			return finding
		}
		var doc struct {
			Issuer                string `json:"issuer"`
			TokenEndpoint         string `json:"token_endpoint"`
			UserInfoEndpoint      string `json:"userinfo_endpoint"`
			AuthorizationEndpoint string `json:"authorization_endpoint"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			finding.Detail = fmt.Sprintf("invalid discovery JSON: %v", err)
			return finding
		}
		var mismatches []string
		if target.ExpectedIssuer != "" && strings.TrimRight(doc.Issuer, "/") != strings.TrimRight(target.ExpectedIssuer, "/") {
			mismatches = append(mismatches, fmt.Sprintf("issuer=%q (want %q)", doc.Issuer, target.ExpectedIssuer))
		}
		if target.ExpectedTokenURL != "" && doc.TokenEndpoint != target.ExpectedTokenURL {
			mismatches = append(mismatches, fmt.Sprintf("token_endpoint=%q (want %q)", doc.TokenEndpoint, target.ExpectedTokenURL))
		}
		if target.ExpectedUserInfo != "" && doc.UserInfoEndpoint != target.ExpectedUserInfo {
			mismatches = append(mismatches, fmt.Sprintf("userinfo_endpoint=%q (want %q)", doc.UserInfoEndpoint, target.ExpectedUserInfo))
		}
		if target.ExpectedTokenURL == "" && strings.TrimSpace(doc.TokenEndpoint) == "" {
			mismatches = append(mismatches, "missing token_endpoint")
		}
		if len(mismatches) > 0 {
			finding.Detail = strings.Join(mismatches, "; ")
			return finding
		}
		finding.OK = true
		return finding
	}

	if slices.Contains(target.AllowedStatuses, resp.StatusCode) {
		finding.OK = true
		return finding
	}
	finding.Detail = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
	return finding
}

func runEndpointProbe(ctx context.Context, client *http.Client, target endpointProbeTarget) probeFinding {
	finding := probeFinding{Name: target.Name, URL: target.URL}
	method := target.Method
	if method == "" {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(ctx, method, target.URL, nil)
	if err != nil {
		finding.Detail = fmt.Sprintf("invalid request: %v", err)
		return finding
	}
	resp, err := noRedirectClient(client).Do(req)
	if err != nil {
		finding.Detail = fmt.Sprintf("request failed: %v", err)
		return finding
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	finding.Status = resp.StatusCode
	if detail, isRedirect := redirectFindingDetail(req.URL, resp.StatusCode, resp.Header.Get("Location")); isRedirect {
		finding.Detail = detail
		return finding
	}
	allowed := target.AllowedStatuses
	if len(allowed) == 0 {
		allowed = defaultInferenceAllowedStatuses
	}
	if slices.Contains(allowed, resp.StatusCode) {
		finding.OK = true
		return finding
	}
	finding.Detail = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
	return finding
}

func (t planProbeTarget) probeURL() string {
	if strings.TrimSpace(t.Path) == "" {
		return t.Upstream
	}
	return strings.TrimRight(t.Upstream, "/") + "/" + strings.TrimLeft(t.Path, "/")
}

func runCodingPlanProbe(ctx context.Context, client *http.Client, target planProbeTarget) probeFinding {
	probeURL := target.probeURL()
	finding := probeFinding{Name: target.Profile, URL: probeURL}
	method := target.Method
	if method == "" {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(ctx, method, probeURL, nil)
	if err != nil {
		finding.Detail = fmt.Sprintf("invalid request: %v", err)
		return finding
	}
	resp, err := noRedirectClient(client).Do(req)
	if err != nil {
		finding.Detail = fmt.Sprintf("request failed: %v", err)
		return finding
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	finding.Status = resp.StatusCode
	if detail, isRedirect := redirectFindingDetail(req.URL, resp.StatusCode, resp.Header.Get("Location")); isRedirect {
		finding.Detail = detail
		return finding
	}
	allowed := target.AllowedStatuses
	if len(allowed) == 0 {
		allowed = fallbackPlanAllowedStatuses
	}
	if slices.Contains(allowed, resp.StatusCode) {
		finding.OK = true
		return finding
	}
	finding.Detail = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
	return finding
}

func runClientVersionChecks(npmManifestPath, nonNPMManifestPath string, now time.Time) []probeFinding {
	var findings []probeFinding

	if npmManifestPath != "" {
		raw, err := os.ReadFile(npmManifestPath)
		if err != nil {
			findings = append(findings, probeFinding{
				Name:   "npm-clients-manifest",
				URL:    npmManifestPath,
				Detail: fmt.Sprintf("read manifest: %v", err),
			})
		} else {
			var manifest struct {
				Dependencies map[string]string `json:"dependencies"`
			}
			if err := json.Unmarshal(raw, &manifest); err != nil {
				findings = append(findings, probeFinding{
					Name:   "npm-clients-manifest",
					URL:    npmManifestPath,
					Detail: fmt.Sprintf("parse manifest: %v", err),
				})
			} else {
				npmChecks := []struct {
					pkg  string
					want string
				}{
					{pkg: "@anthropic-ai/claude-code", want: identity.ClaudeCLIVersion},
					{pkg: "@openai/codex", want: identity.CodexTUIVersion},
					{pkg: "opencode-ai", want: identity.OpenCodeVersion},
				}
				for _, chk := range npmChecks {
					f := probeFinding{Name: chk.pkg, URL: npmManifestPath}
					got, ok := manifest.Dependencies[chk.pkg]
					switch {
					case !ok:
						f.Detail = "missing from manifest"
					case got != chk.want:
						f.Detail = fmt.Sprintf("manifest=%q (identity=%q)", got, chk.want)
					default:
						f.OK = true
					}
					findings = append(findings, f)
				}
			}
		}
	}

	if nonNPMManifestPath != "" {
		raw, err := os.ReadFile(nonNPMManifestPath)
		if err != nil {
			findings = append(findings, probeFinding{
				Name:   "non-npm-clients-manifest",
				URL:    nonNPMManifestPath,
				Detail: fmt.Sprintf("read manifest: %v", err),
			})
		} else {
			var manifest struct {
				Clients map[string]struct {
					Version    string `json:"version"`
					Changelist string `json:"changelist,omitempty"`
					VerifiedAt string `json:"verified_at"`
				} `json:"clients"`
			}
			if err := json.Unmarshal(raw, &manifest); err != nil {
				findings = append(findings, probeFinding{
					Name:   "non-npm-clients-manifest",
					URL:    nonNPMManifestPath,
					Detail: fmt.Sprintf("parse manifest: %v", err),
				})
			} else {
				nonNPMChecks := []struct {
					name       string
					version    string
					changelist string
				}{
					{name: "antigravity", version: identity.AntigravityVersion, changelist: identity.AntigravityChangelist},
					{name: "kimi-code-cli", version: identity.KimiClientVersion},
				}
				for _, chk := range nonNPMChecks {
					f := probeFinding{Name: chk.name, URL: nonNPMManifestPath}
					entry, ok := manifest.Clients[chk.name]
					if !ok {
						f.Detail = "missing from manifest"
						findings = append(findings, f)
						continue
					}
					var issues []string
					if entry.Version != chk.version {
						issues = append(issues, fmt.Sprintf("version=%q (identity=%q)", entry.Version, chk.version))
					}
					if chk.changelist != "" && entry.Changelist != chk.changelist {
						issues = append(issues, fmt.Sprintf("changelist=%q (identity=%q)", entry.Changelist, chk.changelist))
					}
					verifiedAt, err := time.Parse(time.DateOnly, strings.TrimSpace(entry.VerifiedAt))
					if err != nil {
						issues = append(issues, fmt.Sprintf("invalid verified_at=%q", entry.VerifiedAt))
					} else if now.Sub(verifiedAt) > staleAfter {
						issues = append(issues, fmt.Sprintf("verified_at=%s is older than 90 days", entry.VerifiedAt))
					}
					if len(issues) > 0 {
						f.Detail = strings.Join(issues, "; ")
					} else {
						f.OK = true
					}
					findings = append(findings, f)
				}
			}
		}
	}

	return findings
}

func runAnthropicBetaProbe(ctx context.Context, client *http.Client, modelsURL, apiKey string, managedBetas []string, maxIterations int) betaProbeReport {
	report := betaProbeReport{
		Total: len(managedBetas),
	}
	if strings.TrimSpace(apiKey) == "" {
		return report
	}
	report.Checked = true
	if len(managedBetas) == 0 {
		report.Completed = true
		return report
	}
	if maxIterations <= 0 {
		maxIterations = len(managedBetas) + 1
	}

	remaining := slices.Clone(managedBetas)
	var refused []string
	iters := 0
	gotOK := false
	for iters < maxIterations && len(remaining) > 0 {
		iters++
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
		if err != nil {
			report.Error = fmt.Sprintf("invalid request: %v", err)
			break
		}
		req.Header.Set("X-Api-Key", apiKey)
		req.Header.Set("Anthropic-Version", anthropicAPIVersion)
		req.Header.Set("Anthropic-Beta", strings.Join(remaining, ","))

		resp, err := client.Do(req)
		if err != nil {
			report.Error = fmt.Sprintf("request failed: %v", err)
			break
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			report.Error = fmt.Sprintf("read body: %v", readErr)
			break
		}
		if resp.StatusCode == http.StatusOK {
			gotOK = true
			remaining = nil
			break
		}
		if resp.StatusCode == http.StatusBadRequest {
			named := cloak.ExtractRefusedBetas(body)
			if len(named) == 0 {
				report.Error = "HTTP 400 without parseable beta names"
				break
			}
			for _, token := range named {
				if !slices.Contains(refused, token) {
					refused = append(refused, token)
				}
			}
			before := len(remaining)
			remaining = slices.DeleteFunc(remaining, func(b string) bool {
				return slices.Contains(named, b)
			})
			if len(remaining) == before {
				report.Error = fmt.Sprintf("beta probe stopped making progress (refused tokens not in remaining set: %s)", strings.Join(named, ", "))
				break
			}
			continue
		}
		report.Error = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
		break
	}
	slices.Sort(refused)
	report.Refused = refused
	report.Completed = gotOK
	if !gotOK {
		if len(remaining) > 0 {
			slices.Sort(remaining)
			report.Unverified = remaining
		}
		if report.Error == "" {
			if len(remaining) == 0 {
				report.Error = "all managed beta tokens were refused without an HTTP 200 response"
			} else {
				report.Error = fmt.Sprintf("beta probe truncated after %d iterations with %d unverified token(s) remaining", iters, len(remaining))
			}
		}
	}
	return report
}

func (r *codeModeReport) HasDrift() bool {
	if r == nil {
		return false
	}
	for _, f := range r.OAuth {
		if !f.OK {
			return true
		}
	}
	for _, f := range r.Endpoints {
		if !f.OK {
			return true
		}
	}
	for _, f := range r.CodingPlans {
		if !f.OK {
			return true
		}
	}
	for _, f := range r.ClientVersions {
		if !f.OK {
			return true
		}
	}
	return len(r.AnthropicBetas.Refused) > 0 ||
		len(r.AnthropicBetas.Unverified) > 0 ||
		r.AnthropicBetas.Error != "" ||
		(r.AnthropicBetas.Checked && !r.AnthropicBetas.Completed)
}

func (r *codeModeReport) writeMarkdown(out *strings.Builder) {
	if r == nil {
		return
	}
	out.WriteString("\n## Code-mode drift\n\n")

	var oauthFailed []probeFinding
	for _, f := range r.OAuth {
		if !f.OK {
			oauthFailed = append(oauthFailed, f)
		}
	}
	out.WriteString("### OAuth discovery and metadata endpoints\n\n")
	if len(oauthFailed) == 0 {
		fmt.Fprintf(out, "All %d code-mode OAuth endpoints passed read-only checks.\n\n", len(r.OAuth))
	} else {
		for _, f := range oauthFailed {
			fmt.Fprintf(out, "- **%s** (`%s`): %s\n", f.Name, f.URL, f.Detail)
		}
		out.WriteString("\n")
	}

	if len(r.Endpoints) > 0 {
		var endpointFailed []probeFinding
		for _, f := range r.Endpoints {
			if !f.OK {
				endpointFailed = append(endpointFailed, f)
			}
		}
		out.WriteString("### Code-mode inference and device-auth endpoints\n\n")
		if len(endpointFailed) == 0 {
			fmt.Fprintf(out, "All %d code-mode inference and device-auth endpoints passed read-only checks.\n\n", len(r.Endpoints))
		} else {
			for _, f := range endpointFailed {
				fmt.Fprintf(out, "- **%s** (`%s`): %s\n", f.Name, f.URL, f.Detail)
			}
			out.WriteString("\n")
		}
	}

	var planFailed []probeFinding
	for _, f := range r.CodingPlans {
		if !f.OK {
			planFailed = append(planFailed, f)
		}
	}
	out.WriteString("### Coding-plan upstream hosts\n\n")
	if len(planFailed) == 0 {
		fmt.Fprintf(out, "All %d coding-plan upstream hosts passed read-only health probes.\n\n", len(r.CodingPlans))
	} else {
		for _, f := range planFailed {
			fmt.Fprintf(out, "- **%s** (`%s`): %s\n", f.Name, f.URL, f.Detail)
		}
		out.WriteString("\n")
	}

	if len(r.ClientVersions) > 0 {
		var versionFailed []probeFinding
		for _, f := range r.ClientVersions {
			if !f.OK {
				versionFailed = append(versionFailed, f)
			}
		}
		out.WriteString("### Client identity versions\n\n")
		if len(versionFailed) == 0 {
			fmt.Fprintf(out, "All %d tracked client identity versions match their manifests and are fresh.\n\n", len(r.ClientVersions))
		} else {
			for _, f := range versionFailed {
				fmt.Fprintf(out, "- **%s** (`%s`): %s\n", f.Name, f.URL, f.Detail)
			}
			out.WriteString("\n")
		}
	}

	out.WriteString("### Managed Anthropic beta tokens\n\n")
	switch {
	case !r.AnthropicBetas.Checked:
		fmt.Fprintf(out, "Not checked (`ANTHROPIC_API_KEY` not set); %d managed beta tokens defined in `%s`.\n", r.AnthropicBetas.Total, claudeBetasSourcePath)
	case len(r.AnthropicBetas.Refused) > 0:
		fmt.Fprintf(out, "Remove refused beta tokens from `%s`:\n\n", claudeBetasSourcePath)
		fmt.Fprintf(out, "- **refused**: `%s`\n", strings.Join(r.AnthropicBetas.Refused, "`, `"))
		if r.AnthropicBetas.Error != "" {
			fmt.Fprintf(out, "- **warning**: %s\n", r.AnthropicBetas.Error)
		}
		if len(r.AnthropicBetas.Unverified) > 0 {
			fmt.Fprintf(out, "- **unverified**: `%s`\n", strings.Join(r.AnthropicBetas.Unverified, "`, `"))
		}
	case r.AnthropicBetas.Error != "" || !r.AnthropicBetas.Completed:
		errMsg := r.AnthropicBetas.Error
		if errMsg == "" {
			errMsg = "probe did not complete with HTTP 200"
		}
		fmt.Fprintf(out, "Warning: beta verification probe incomplete: %s.\n", errMsg)
		if len(r.AnthropicBetas.Unverified) > 0 {
			fmt.Fprintf(out, "- **unverified**: `%s`\n", strings.Join(r.AnthropicBetas.Unverified, "`, `"))
		}
	default:
		fmt.Fprintf(out, "All %d managed Anthropic beta tokens were accepted.\n", r.AnthropicBetas.Total)
	}
}
