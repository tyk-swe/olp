package identity

import (
	"crypto/sha256"
	"encoding/binary"
	"strings"
)

const (
	ClaudeCLIVersion   = "2.1.358"
	ClaudeCLIUserAgent = "claude-cli/" + ClaudeCLIVersion + " (external, cli)"

	CodexOriginator   = "codex_cli_rs"
	CodexCLIUserAgent = CodexOriginator + "/" + CodexTUIVersion + " (Mac OS 26.5.2; arm64) Apple_Terminal/455"

	CodexTUIVersion    = "0.180.0"
	CodexTUIOriginator = "codex-tui"
	CodexTUIUserAgent  = CodexTUIOriginator + "/" + CodexTUIVersion + " (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")"

	OpenCodeVersion   = "1.19.6"
	OpenCodeUserAgent = "opencode/latest/" + OpenCodeVersion + "/cli"

	AntigravityVersion    = "2.40.0"
	AntigravityChangelist = "1042482837"
	AntigravityUserAgent  = "antigravity/hub/" + AntigravityVersion + " (aidev_client; os_type=darwin; arch=arm64; cl=" + AntigravityChangelist + ")"

	KimiClientVersion = "2.10.1"
	KimiUserAgent     = "kimi-code-cli/" + KimiClientVersion
)

var codexTUIUserAgents = []string{
	CodexTUIUserAgent,
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Mac OS 26.5.2; arm64) Ghostty/1.2.3 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Mac OS 26.4.1; arm64) WezTerm/20250601 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Mac OS 26.5.2; arm64) Apple_Terminal/455 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Mac OS 26.4.1; arm64) kitty/0.41.1 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Ubuntu 26.4.0; x86_64) kitty/0.41.1 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Ubuntu 26.4.0; x86_64) alacritty/0.15.1 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
	CodexTUIOriginator + "/" + CodexTUIVersion + " (Ubuntu 26.4.0; arm64) tmux/3.5a (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")",
}

// CodexTUIUserAgentForAccount deterministically assigns one realistic Codex TUI
// client profile per pooled account so unrelated accounts do not share an
// identical terminal/OS signature.
func CodexTUIUserAgentForAccount(accountID string) string {
	trimmed := strings.TrimSpace(accountID)
	if trimmed == "" {
		return CodexTUIUserAgent
	}
	sum := sha256.Sum256([]byte("olp-codex-ua\x00" + trimmed))
	idx := binary.BigEndian.Uint64(sum[:8]) % uint64(len(codexTUIUserAgents))
	return codexTUIUserAgents[idx]
}
