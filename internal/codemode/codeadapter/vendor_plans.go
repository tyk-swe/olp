package codeadapter

import (
	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeplans"
)

var keyEnrollmentNotes = []string{
	"Enrollment stores the pasted coding-plan key and identifies it by fingerprint; it qualifies no inference, entitlement or allowance.",
	"Hard token budgets require a separately proven operation/model bound; this adapter supplies none.",
}

func zaiCodingVendor() Vendor {
	return Vendor{
		Adapter:    codemode.AdapterZAICoding,
		Name:       "GLM Coding Plan",
		profiles:   []string{codeplans.ZAIProfile, codeplans.BigModelProfile},
		manifest:   codeplans.ZAIManifest,
		KeyGrant:   true,
		credential: keyCredential,
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "anthropic/v1/messages", Protocol: codemode.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "coding/paas/v4/chat/completions", Protocol: codemode.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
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
		Adapter:    codemode.AdapterMiniMaxPlan,
		Name:       "MiniMax M Plan",
		profiles:   []string{codeplans.MiniMaxProfile, codeplans.MiniMaxCNProfile},
		manifest:   codeplans.MiniMaxManifest,
		KeyGrant:   true,
		credential: keyCredential,
		allowanceSignals: map[string]AllowanceSignalInfo{
			codeplans.MiniMaxProfile:   {Signal: AllowanceSignalRemainsUnqualified, Reason: "live-qualification-pending"},
			codeplans.MiniMaxCNProfile: {Signal: AllowanceSignalRemainsUnqualified, Reason: "live-qualification-pending"},
		},
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "anthropic/v1/messages", Protocol: codemode.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1/chat/completions", Protocol: codemode.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "minimax-coding-plan", URLSuffix: "/v1", Protocol: codemode.ProtocolMessages}},
		classify:        classifyMiniMax,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"MiniMax's terms govern M Plan use; OLP forwards this client's requests unmodified but cannot guarantee that MiniMax accepts pooled use.", "Active allowance reads are fixture-proven only. Their schema is pinned from the vendor client."},
	}
}

func kimiCodeVendor() Vendor {
	return Vendor{
		Adapter:             codemode.AdapterKimiCode,
		Name:                "Kimi Code",
		profiles:            []string{codeplans.KimiProfile, codeplans.KimiCNProfile},
		manifest:            codeplans.KimiManifest,
		KeyGrant:            true,
		credential:          keyCredential,
		defaultCloakProfile: CloakProfileKimiCode,
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "v1/messages", Protocol: codemode.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "X-Api-Key", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "v1/chat/completions", Protocol: codemode.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "kimi-code-plan-global", URLSuffix: "/v1"}},
		classify:        classifyKimi,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"Kimi's terms forbid altering the client's identity; OLP forwards this client's own User-Agent and requests unmodified but cannot guarantee that Kimi accepts pooled use."},
	}
}

func qwenTokenPlanVendor() Vendor {
	return Vendor{
		Adapter:    codemode.AdapterQwenTokenPlan,
		Name:       "Qwen Token Plan",
		profiles:   []string{codeplans.QwenTokenPlanProfile, codeplans.QwenTokenPlanCNProfile},
		manifest:   codeplans.QwenTokenPlanManifest,
		KeyGrant:   true,
		credential: keyCredential,
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "apps/anthropic/v1/messages", Protocol: codemode.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
			{ClientPath: "v1/chat/completions", UpstreamPath: "compatible-mode/v1/chat/completions", Protocol: codemode.ProtocolChat, Operation: "chat/completions", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
		},
		clients:         []Client{{ID: ClientClaudeCode}, {ID: ClientOpenCode, Provider: "alibaba-token-plan", URLSuffix: "/v1"}},
		classify:        classifyQwen,
		enrollmentNotes: keyEnrollmentNotes,
		notes:           []string{"Alibaba's terms govern Token Plan use; OLP forwards this client's requests unmodified but cannot guarantee that Alibaba accepts pooled use."},
	}
}
