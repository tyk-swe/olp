package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
)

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
