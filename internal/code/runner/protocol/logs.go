package protocol

import "regexp"

var secrets = regexp.MustCompile(`(?i)[a-f0-9]{64}|(?:bearer|basic)[ \t]+[^\s"']+|(?:auth|token|secret|password|api[_-]?key|authorization|cookie)["']?[ \t]*[:=][ \t]*[^\r\n]+|https?://[^\s/]+@`)

func RedactLog(s string) string {
	return secrets.ReplaceAllString(s, "[REDACTED]")
}
