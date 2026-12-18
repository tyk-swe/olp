package code

const (
	ClaudeCLIVersion   = "2.1.321"
	ClaudeCLIUserAgent = "claude-cli/" + ClaudeCLIVersion + " (external, cli)"

	CodexOriginator   = "codex_cli_rs"
	CodexCLIUserAgent = CodexOriginator + "/" + CodexTUIVersion + " (Mac OS 26.5.2; arm64) Apple_Terminal/455"

	CodexTUIVersion    = "0.178.0"
	CodexTUIOriginator = "codex-tui"
	CodexTUIUserAgent  = CodexTUIOriginator + "/" + CodexTUIVersion + " (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (" + CodexTUIOriginator + "; " + CodexTUIVersion + ")"
)
