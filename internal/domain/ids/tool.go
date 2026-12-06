package ids

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	toolAliasPattern   = regexp.MustCompile(`^t_[a-f0-9]{32}_[a-f0-9]{32}$`)
	meteredToolPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	toolCatalogDigest  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	executableName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func ToolAlias(server, name string) string {
	digest := sha256.Sum256([]byte(name))
	return "t_" + strings.ReplaceAll(server, "-", "") + "_" + hex.EncodeToString(digest[:16])
}

func ValidToolAlias(value string) bool {
	return toolAliasPattern.MatchString(value)
}

func ValidToolCatalogDigest(value string) bool {
	return toolCatalogDigest.MatchString(value)
}

func ValidExecutableDigest(value string) bool {
	return toolCatalogDigest.MatchString(value)
}

func ValidExecutable(value string) bool {
	return executableName.MatchString(value)
}

func ValidMeteredTool(value string) bool {
	return meteredToolPattern.MatchString(value)
}
