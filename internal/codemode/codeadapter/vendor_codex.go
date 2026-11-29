package codeadapter

import (
	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codexauth"
)

func codexVendor() Vendor {
	return Vendor{
		Adapter:             codemode.AdapterCodex,
		Name:                "Codex",
		profiles:            []string{codexauth.ProfileID},
		manifest:            codexauth.Manifest,
		credential:          codexCredential,
		defaultCloakProfile: CloakProfileCodexCLI,
		compatibilityOriginator: func(route codemode.Route) string {
			if route.CodexCLIIdentity {
				return "codex_cli_rs"
			}
			return ""
		},
		allowanceSignals: map[string]AllowanceSignalInfo{
			codexauth.ProfileID: {Signal: AllowanceSignalProven},
		},
		endpoints: []Endpoint{
			{ClientPath: "responses", UpstreamPath: "responses", Protocol: codemode.ProtocolResponses, Operation: "responses", Identity: IdentityCodex, CredentialHeader: "Authorization", Observation: ObserveCodex, transports: HTTP | WebSocket},
			{ClientPath: "responses/compact", UpstreamPath: "responses/compact", Protocol: codemode.ProtocolResponses, Operation: "responses/compact", Identity: IdentityCodex, CredentialHeader: "Authorization", Observation: ObserveCodex, transports: HTTP},
		},
		translations: []Translation{
			{
				ClientPath:       "v1/messages",
				UpstreamEndpoint: "responses",
				Protocol:         codemode.ProtocolMessages,
				Client:           Client{ID: ClientClaudeCode},
				Enabled:          func(route codemode.Route) bool { return route.MessagesToCodex },
			},
			{
				ClientPath:       "v1/chat/completions",
				UpstreamEndpoint: "responses",
				Protocol:         codemode.ProtocolChat,
				Client:           Client{ID: ClientOpenCode, Provider: "olp-codex", URLSuffix: "/v1", Protocol: codemode.ProtocolChat},
				Enabled:          func(route codemode.Route) bool { return route.ChatToCodex },
			},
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
