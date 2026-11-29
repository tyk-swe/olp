package toolidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	aliasPattern   = regexp.MustCompile(`^t_[a-f0-9]{32}_[a-f0-9]{32}$`)
	meteredPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	catalogDigest  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	executableName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func Alias(server, name string) string {
	digest := sha256.Sum256([]byte(name))
	return "t_" + strings.ReplaceAll(server, "-", "") + "_" + hex.EncodeToString(digest[:16])
}

func ValidAlias(value string) bool {
	return aliasPattern.MatchString(value)
}

func ValidCatalogDigest(value string) bool {
	return catalogDigest.MatchString(value)
}

func ValidExecutableDigest(value string) bool {
	return catalogDigest.MatchString(value)
}

func ValidExecutable(value string) bool {
	return executableName.MatchString(value)
}

func ValidMeteredName(value string) bool {
	return meteredPattern.MatchString(value)
}
