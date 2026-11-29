package codeadapter

import (
	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/claudeauth"
)

func claudeVendor() Vendor {
	return Vendor{
		Adapter:             codemode.AdapterClaude,
		Name:                "Claude",
		profiles:            []string{claudeauth.ProfileID},
		manifest:            claudeauth.Manifest,
		credential:          claudeCredential,
		defaultCloakProfile: CloakProfileClaudeCodeCLI,
		extra:               []string{"Anthropic-Beta"},
		endpoints: []Endpoint{
			{ClientPath: "v1/messages", UpstreamPath: "v1/messages", Protocol: codemode.ProtocolMessages, Operation: "messages", Identity: IdentityClient, CredentialHeader: "Authorization", Observation: ObserveUsage, transports: HTTP},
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
