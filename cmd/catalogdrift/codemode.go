package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

const (
	maxProbeBodyBytes      = 1 << 20
	maxBetaProbeIterations = 8
	anthropicAPIVersion    = "2023-06-01"
	claudeBetasSourcePath  = "internal/code/cloak/claude_betas.go"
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

type planProbeTarget struct {
	Profile  string
	Upstream string
}

type codeModeConfig struct {
	OAuthTargets       []oauthProbeTarget
	PlanTargets        []planProbeTarget
	AnthropicModelsURL string
	ManagedBetas       []string
}

type probeFinding struct {
	Name   string
	URL    string
	OK     bool
	Status int
	Detail string
}

type betaProbeReport struct {
	Checked bool
	Total   int
	Refused []string
	Error   string
}

type codeModeReport struct {
	OAuth          []probeFinding
	CodingPlans    []probeFinding
	AnthropicBetas betaProbeReport
}

func defaultCodeModeConfig() codeModeConfig {
	anthropicModelsURL := "https://api.anthropic.com/v1/models?limit=1"
	if contract, ok := vendors.Lookup("anthropic"); ok && contract.Endpoint != "" {
		anthropicModelsURL = strings.TrimRight(contract.Endpoint, "/") + "/models?limit=1"
	}
	return codeModeConfig{
		OAuthTargets: []oauthProbeTarget{
			{
				Name:           "codex-oauth-discovery",
				Method:         http.MethodGet,
				URL:            strings.TrimRight(codex.Issuer, "/") + "/.well-known/openid-configuration",
				Discovery:      true,
				ExpectedIssuer: codex.Issuer,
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
		PlanTargets: []planProbeTarget{
			{Profile: plans.OpenCodeGoProfile, Upstream: plans.OpenCodeGoUpstream},
			{Profile: plans.OpenDesignGoProfile, Upstream: plans.OpenDesignGoUpstream},
			{Profile: plans.ZAIProfile, Upstream: plans.ZAIUpstream},
			{Profile: plans.BigModelProfile, Upstream: plans.BigModelUpstream},
			{Profile: plans.MiniMaxProfile, Upstream: plans.MiniMaxUpstream},
			{Profile: plans.MiniMaxCNProfile, Upstream: plans.MiniMaxCNUpstream},
			{Profile: plans.KimiProfile, Upstream: plans.KimiUpstream},
			{Profile: plans.KimiCNProfile, Upstream: plans.KimiCNUpstream},
			{Profile: plans.QwenTokenPlanProfile, Upstream: plans.QwenTokenPlanUpstream},
			{Profile: plans.QwenTokenPlanCNProfile, Upstream: plans.QwenTokenPlanCNUpstream},
		},
		AnthropicModelsURL: anthropicModelsURL,
		ManagedBetas:       cloak.ManagedClaudeBetas(),
	}
}

func probeCodeMode(ctx context.Context, client *http.Client, cfg codeModeConfig, getenv func(string) string) *codeModeReport {
	if client == nil {
		client = http.DefaultClient
	}
	report := &codeModeReport{
		OAuth:       make([]probeFinding, 0, len(cfg.OAuthTargets)),
		CodingPlans: make([]probeFinding, 0, len(cfg.PlanTargets)),
	}
	for _, target := range cfg.OAuthTargets {
		report.OAuth = append(report.OAuth, runOAuthProbe(ctx, client, target))
	}
	for _, target := range cfg.PlanTargets {
		report.CodingPlans = append(report.CodingPlans, runCodingPlanProbe(ctx, client, target))
	}
	apiKey := ""
	if getenv != nil {
		apiKey = strings.TrimSpace(getenv("ANTHROPIC_API_KEY"))
	}
	report.AnthropicBetas = runAnthropicBetaProbe(ctx, client, cfg.AnthropicModelsURL, apiKey, cfg.ManagedBetas)
	return report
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

func runCodingPlanProbe(ctx context.Context, client *http.Client, target planProbeTarget) probeFinding {
	finding := probeFinding{Name: target.Profile, URL: target.Upstream}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target.Upstream, nil)
	if err != nil {
		finding.Detail = fmt.Sprintf("invalid request: %v", err)
		return finding
	}
	resp, err := client.Do(req)
	if err != nil {
		finding.Detail = fmt.Sprintf("request failed: %v", err)
		return finding
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	finding.Status = resp.StatusCode
	switch resp.StatusCode {
	case http.StatusOK,
		http.StatusNoContent,
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusMethodNotAllowed:
		finding.OK = true
	default:
		finding.Detail = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
	}
	return finding
}

func runAnthropicBetaProbe(ctx context.Context, client *http.Client, modelsURL, apiKey string, managedBetas []string) betaProbeReport {
	report := betaProbeReport{
		Total: len(managedBetas),
	}
	if strings.TrimSpace(apiKey) == "" {
		return report
	}
	report.Checked = true
	if len(managedBetas) == 0 {
		return report
	}

	remaining := slices.Clone(managedBetas)
	var refused []string
	for iter := 0; iter < maxBetaProbeIterations && len(remaining) > 0; iter++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
		if err != nil {
			report.Error = fmt.Sprintf("invalid request: %v", err)
			return report
		}
		req.Header.Set("X-Api-Key", apiKey)
		req.Header.Set("Anthropic-Version", anthropicAPIVersion)
		req.Header.Set("Anthropic-Beta", strings.Join(remaining, ","))

		resp, err := client.Do(req)
		if err != nil {
			report.Error = fmt.Sprintf("request failed: %v", err)
			return report
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			report.Error = fmt.Sprintf("read body: %v", readErr)
			return report
		}
		if resp.StatusCode == http.StatusOK {
			break
		}
		if resp.StatusCode == http.StatusBadRequest {
			named := cloak.ExtractRefusedBetas(body)
			if len(named) == 0 {
				report.Error = "HTTP 400 without parseable beta names"
				break
			}
			progressed := false
			for _, token := range named {
				if !slices.Contains(refused, token) {
					refused = append(refused, token)
					progressed = true
				}
			}
			if !progressed {
				break
			}
			remaining = slices.DeleteFunc(remaining, func(b string) bool {
				return slices.Contains(named, b)
			})
			continue
		}
		report.Error = fmt.Sprintf("unexpected HTTP %d", resp.StatusCode)
		break
	}
	slices.Sort(refused)
	report.Refused = refused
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
	for _, f := range r.CodingPlans {
		if !f.OK {
			return true
		}
	}
	return len(r.AnthropicBetas.Refused) > 0 || r.AnthropicBetas.Error != ""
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

	out.WriteString("### Managed Anthropic beta tokens\n\n")
	switch {
	case !r.AnthropicBetas.Checked:
		fmt.Fprintf(out, "Not checked (`ANTHROPIC_API_KEY` not set); %d managed beta tokens defined in `%s`.\n", r.AnthropicBetas.Total, claudeBetasSourcePath)
	case len(r.AnthropicBetas.Refused) > 0:
		fmt.Fprintf(out, "Remove refused beta tokens from `%s`:\n\n", claudeBetasSourcePath)
		fmt.Fprintf(out, "- **refused**: `%s`\n", strings.Join(r.AnthropicBetas.Refused, "`, `"))
		if r.AnthropicBetas.Error != "" {
			fmt.Fprintf(out, "- **probe error**: %s\n", r.AnthropicBetas.Error)
		}
	case r.AnthropicBetas.Error != "":
		fmt.Fprintf(out, "Beta verification probe failed: %s.\n", r.AnthropicBetas.Error)
	default:
		fmt.Fprintf(out, "All %d managed Anthropic beta tokens were accepted.\n", r.AnthropicBetas.Total)
	}
}
