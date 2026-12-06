package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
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
