package ids

import "regexp"

var pluginDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidPluginDigest(value string) bool {
	return pluginDigest.MatchString(value)
}
