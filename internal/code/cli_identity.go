package code

import "github.com/tyk-swe/olp/internal/code/identity"

const (
	ClaudeCLIVersion   = identity.ClaudeCLIVersion
	ClaudeCLIUserAgent = identity.ClaudeCLIUserAgent

	CodexOriginator   = identity.CodexOriginator
	CodexCLIUserAgent = identity.CodexCLIUserAgent

	CodexTUIVersion    = identity.CodexTUIVersion
	CodexTUIOriginator = identity.CodexTUIOriginator
	CodexTUIUserAgent  = identity.CodexTUIUserAgent

	OpenCodeVersion   = identity.OpenCodeVersion
	OpenCodeUserAgent = identity.OpenCodeUserAgent

	AntigravityVersion    = identity.AntigravityVersion
	AntigravityChangelist = identity.AntigravityChangelist
	AntigravityUserAgent  = identity.AntigravityUserAgent

	KimiClientVersion = identity.KimiClientVersion
	KimiUserAgent     = identity.KimiUserAgent
)

// CodexTUIUserAgentForAccount deterministically assigns one realistic Codex TUI
// client profile per pooled account so unrelated accounts do not share an
// identical terminal/OS signature.
func CodexTUIUserAgentForAccount(accountID string) string {
	return identity.CodexTUIUserAgentForAccount(accountID)
}
