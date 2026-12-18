package adapter

import (
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/plans"
)

const (
	openCodeInferenceGoBase      = "https://opencode.ai/inference/go"
	openCodeInferenceGoOpenAI    = openCodeInferenceGoBase + "/openai/v1"
	openCodeInferenceGoAnthropic = openCodeInferenceGoBase + "/anthropic"
)

func claudeVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterClaude,
		Name:       "Claude",
		profiles:   []string{claude.ProfileID},
		manifest:   claude.Manifest,
		credential: claudeCredential,
		extra:      []string{"Anthropic-Beta"},
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:  []Client{{ID: ClientClaudeCode}},
		classify: classifyClaude,
		enrollmentNotes: []string{
			"Enrollment verifies the account and organization through the OAuth profile endpoint. It does not qualify inference, entitlement or allowance.",
			"Claude subscription forwarding and native tool workflows are fixture-tested only. Live subscription inference is not qualified.",
			"Hard token budgets require a separately proven operation/model bound; this authentication adapter supplies none.",
		},
	}
}

func antigravityVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterAntigravity,
		Name:       "Antigravity",
		profiles:   []string{antigravity.ProfileID},
		manifest:   antigravity.Manifest,
		credential: antigravityCredential,
		modelProtocol: func(model string) code.Protocol {
			if strings.HasPrefix(model, "gemini-") {
				return code.ProtocolChat
			}
			return ""
		},
		endpoints: []Endpoint{
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1internal:generateContent", StreamUpstreamPath: "v1internal:streamGenerateContent", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP, Target: TargetAntigravity},
		},
		clients:  []Client{{ID: ClientOpenCode, Provider: "olp-antigravity", URLSuffix: "/v1", Protocol: code.ProtocolChat}},
		classify: classifyAntigravity,
		enrollmentNotes: []string{
			"Supply an authorized Google desktop OAuth client ID as the provider option. Complete masked enrollment with callback_url and client_secret JSON. Client secrets and refresh tokens remain encrypted.",
			"Enrollment verifies the Google subject and an existing cloudcode project. It does not onboard accounts or establish live inference, entitlement, allowance or hard token bounds.",
		},
		notes: []string{"The route translation policy enables controlled Gemini text and function tools over HTTP or SSE. Signed reasoning, media and server tools are unsupported. Client identity and prompt compatibility remain disabled. Live subscription and OpenCode workflow qualification remain pending."},
	}
}

func codexVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterCodex,
		Name:       "Codex",
		profiles:   []string{codex.ProfileID},
		manifest:   codex.Manifest,
		credential: codexCredential,
		compatibilityOriginator: func(route code.Route) string {
			if route.CodexCLIIdentity {
				return code.CodexOriginator
			}
			return ""
		},
		allowanceSignals: map[string]AllowanceSignalInfo{
			codex.ProfileID: {Signal: AllowanceSignalProven},
		},
		endpoints: []Endpoint{
			{ClientPath: "responses", UpstreamPath: "responses", Protocol: code.ProtocolResponses, Operation: "responses", Identity: IdentityCodex, CredentialHeader: "Authorization", Observation: ObserveCodex, transports: HTTP | WebSocket},
			{ClientPath: "responses/compact", UpstreamPath: "responses/compact", Protocol: code.ProtocolResponses, Operation: "responses/compact", Identity: IdentityCodex, CredentialHeader: "Authorization", Observation: ObserveCodex, transports: HTTP},
		},
		extra:            []string{"Chatgpt-Account-Id"},
		clients:          []Client{{ID: ClientCodex}},
		classify:         classifyCodex,
		initialRejection: codexInitialRejection,
		enrollmentNotes: []string{
			"Enrollment validates authorization only; live subscription inference and client workflow qualification must be established separately.",
			"Hard token budgets require a separately proven operation/model bound; this authentication adapter supplies none.",
			"ChatGPT cloud tasks, standalone web search, account management and FedRAMP accounts are outside this local code-mode configuration.",
		},
	}
}

func openCodeGoVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterOpenCodeGo,
		Name:       "OpenCode Go",
		profiles:   []string{plans.OpenCodeGoProfile},
		manifest:   plans.OpenCodeGoManifest,
		KeyGrant:   true,
		credential: keyCredential,
		modelProtocol: func(model string) code.Protocol {
			switch model = strings.ToLower(model); {
			case strings.HasPrefix(model, "minimax"), strings.HasPrefix(model, "qwen"):
				return code.ProtocolMessages
			case strings.HasPrefix(model, "gpt"), strings.HasPrefix(model, "grok"):
				return code.ProtocolResponses
			}
			return code.ProtocolChat
		},
		endpoints: []Endpoint{
			{ClientPath: "v1/chat/completions", UpstreamPath: "chat/completions", AlternateBaseURL: openCodeInferenceGoOpenAI, AlternateUpstreamPath: "chat/completions", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/messages", UpstreamPath: "messages", AlternateBaseURL: openCodeInferenceGoAnthropic, AlternateUpstreamPath: "v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "X-Api-Key", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/responses", UpstreamPath: "responses", AlternateBaseURL: openCodeInferenceGoOpenAI, AlternateUpstreamPath: "responses", Protocol: code.ProtocolResponses, Operation: "responses", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientOpenCode, Provider: "opencode-go", URLSuffix: "/v1"}, {ID: ClientClaudeCode}},
		classify:        classifyOpenCodeGo,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"OpenCode Go's terms govern its use; OLP forwards this client's requests unmodified but cannot guarantee that OpenCode accepts pooled use."},
		clientNotes:     map[string][]string{ClientClaudeCode: {"OpenCode Go serves Anthropic Messages only for some models, such as MiniMax and Qwen, so Claude Code is offered only those."}},
	}
}

func openDesignGoVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterOpenDesignGo,
		Name:       "OpenDesign Go",
		profiles:   []string{plans.OpenDesignGoProfile},
		manifest:   plans.OpenDesignGoManifest,
		KeyGrant:   true,
		credential: keyCredential,
		endpoints: []Endpoint{
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1/chat/completions", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/messages", UpstreamPath: "v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/responses", UpstreamPath: "v1/responses", Protocol: code.ProtocolResponses, Operation: "responses", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "responses", UpstreamPath: "v1/responses", Protocol: code.ProtocolResponses, Operation: "responses", Identity: IdentityCodex, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientOpenCode, Provider: "opendesign-go", URLSuffix: "/v1"}, {ID: ClientClaudeCode}, {ID: ClientCodex}},
		classify:        classifyOpenDesignGo,
		enrollmentNotes: keyEnrollmentNotes,
		notes: []string{
			"OpenDesign Go serves every model on Chat Completions, Messages and Responses; each client uses its native protocol.",
			"OpenDesign's terms govern Go plan use; OLP forwards this client's requests unmodified but cannot guarantee that OpenDesign accepts pooled use.",
			"OpenDesign's Coding Plan allowance needs a separate control key and control plane, so this adapter has no active allowance read.",
		},
	}
}

var keyEnrollmentNotes = []string{
	"Enrollment stores the pasted coding-plan key and identifies it by fingerprint; it qualifies no inference, entitlement or allowance.",
	"Hard token budgets require a separately proven operation/model bound; this adapter supplies none.",
}

func zaiCodingVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterZAICoding,
		Name:       "GLM Coding Plan",
		profiles:   []string{plans.ZAIProfile, plans.BigModelProfile},
		manifest:   plans.ZAIManifest,
		KeyGrant:   true,
		credential: keyCredential,
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "anthropic/v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "coding/paas/v4/chat/completions", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "zai-coding-plan", URLSuffix: "/v1"}},
		classify:        classifyGLM,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"Z.ai restricts the GLM Coding Plan to its officially supported coding tools; OLP forwards this client's requests unmodified but cannot guarantee that Z.ai accepts pooled use.", "Ordering runs on weights plus cooldown; this adapter has no qualified allowance signal."},
		clientNotes:     map[string][]string{ClientOpenCode: {"Research services require an explicit route research binding to a Z.ai global account. Vision is not supported."}},
	}
}

func miniMaxPlanVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterMiniMaxPlan,
		Name:       "MiniMax M Plan",
		profiles:   []string{plans.MiniMaxProfile, plans.MiniMaxCNProfile},
		manifest:   plans.MiniMaxManifest,
		KeyGrant:   true,
		credential: keyCredential,
		allowanceSignals: map[string]AllowanceSignalInfo{
			plans.MiniMaxProfile:   {Signal: AllowanceSignalRemainsUnqualified, Reason: "live-qualification-pending"},
			plans.MiniMaxCNProfile: {Signal: AllowanceSignalRemainsUnqualified, Reason: "live-qualification-pending"},
		},
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "anthropic/v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1/chat/completions", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "minimax-coding-plan", URLSuffix: "/v1", Protocol: code.ProtocolMessages}},
		classify:        classifyMiniMax,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"MiniMax's terms govern M Plan use; OLP forwards this client's requests unmodified but cannot guarantee that MiniMax accepts pooled use.", "Active allowance reads are fixture-proven only. Their schema is pinned from the vendor client."},
	}
}

func kimiCodeVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterKimiCode,
		Name:       "Kimi Code",
		profiles:   []string{plans.KimiProfile, plans.KimiCNProfile},
		manifest:   plans.KimiManifest,
		KeyGrant:   true,
		credential: keyCredential,
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "X-Api-Key", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1/chat/completions", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "kimi-code-plan-global", URLSuffix: "/v1"}},
		classify:        classifyKimi,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"Kimi's terms forbid altering the client's identity; OLP forwards this client's own User-Agent and requests unmodified but cannot guarantee that Kimi accepts pooled use."},
	}
}

func qwenTokenPlanVendor() Vendor {
	return Vendor{
		Adapter:    code.AdapterQwenTokenPlan,
		Name:       "Qwen Token Plan",
		profiles:   []string{plans.QwenTokenPlanProfile, plans.QwenTokenPlanCNProfile},
		manifest:   plans.QwenTokenPlanManifest,
		KeyGrant:   true,
		credential: keyCredential,
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "apps/anthropic/v1/messages", Protocol: code.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "compatible-mode/v1/chat/completions", Protocol: code.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "alibaba-token-plan", URLSuffix: "/v1"}},
		classify:        classifyQwen,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"Alibaba's terms govern Token Plan use; OLP forwards this client's requests unmodified but cannot guarantee that Alibaba accepts pooled use."},
	}
}
