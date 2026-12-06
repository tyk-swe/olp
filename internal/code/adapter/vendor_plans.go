package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/plans"
)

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
