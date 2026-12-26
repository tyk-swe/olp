package routing

import (
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

type wildcardRoute struct {
	prefix string
	slug   string
}

// IsWildcardTargetPattern reports whether a target's upstream model field is a
// wildcard template (such as "*" or "anthropic/*") rather than a fixed model.
func IsWildcardTargetPattern(pattern string) bool {
	return strings.Contains(pattern, "*")
}

// ValidWildcardTargetPattern validates an upstream model pattern on a wildcard
// route target. Supported forms are "*" (the matched suffix as-is) or a single
// trailing "*" after a valid identifier prefix (e.g. "anthropic/*" or
// "us.anthropic.*").
func ValidWildcardTargetPattern(pattern string) bool {
	if pattern == "*" {
		return true
	}
	if len(pattern) == 0 || len(pattern) > 256 || strings.Count(pattern, "*") != 1 {
		return false
	}
	prefix, ok := strings.CutSuffix(pattern, "*")
	if !ok || prefix == "" || strings.Contains(prefix, "..") {
		return false
	}
	// Check that prefix + "a" is a valid upstream model identifier (allowing
	// prefixes ending in "/" or "." or "-").
	return ids.ValidWildcardModelSuffix(prefix + "a")
}

// ResolveTargetModel binds a wildcard target pattern against the captured
// model suffix. Fixed model names (without "*") are returned unchanged.
func ResolveTargetModel(pattern, suffix string) (string, bool) {
	if !IsWildcardTargetPattern(pattern) {
		return pattern, pattern != ""
	}
	if !ids.ValidWildcardModelSuffix(suffix) {
		return "", false
	}
	if pattern == "*" {
		return suffix, true
	}
	prefix, ok := strings.CutSuffix(pattern, "*")
	if !ok || strings.Contains(prefix, "*") {
		return "", false
	}
	resolved := prefix + suffix
	if !ids.ValidWildcardModelSuffix(resolved) {
		return "", false
	}
	return resolved, true
}

// BindRouteTargets returns a copy of route with any wildcard target patterns
// resolved against suffix.
func BindRouteTargets(route Route, suffix string) Route {
	bound := cloneRoute(route)
	for i := range bound.Targets {
		if resolved, ok := ResolveTargetModel(bound.Targets[i].ProviderModel, suffix); ok {
			bound.Targets[i].ProviderModel = resolved
		}
	}
	return bound
}

// ExpandWildcardModelSuffix extracts the route suffix for a concrete upstream
// model that matches a target's wildcard pattern.
func ExpandWildcardModelSuffix(pattern, upstreamModel string) (string, bool) {
	if !IsWildcardTargetPattern(pattern) {
		return "", false
	}
	if pattern == "*" {
		return upstreamModel, ids.ValidWildcardModelSuffix(upstreamModel)
	}
	prefix, ok := strings.CutSuffix(pattern, "*")
	if !ok || strings.Contains(prefix, "*") || !strings.HasPrefix(upstreamModel, prefix) {
		return "", false
	}
	suffix := strings.TrimPrefix(upstreamModel, prefix)
	return suffix, ids.ValidWildcardModelSuffix(suffix)
}

// BindPinnedTarget verifies the concrete model recorded for a retained
// resource against its published target. A wildcard must round-trip through
// the same binding rules as a new request. Fixed targets have no suffix.
func BindPinnedTarget(routeSlug, pattern, model string) (string, bool) {
	if !IsWildcardTargetPattern(pattern) {
		return "", model != "" && pattern == model
	}
	if !ids.IsWildcardRouteSlug(routeSlug) {
		return "", false
	}
	suffix, ok := ExpandWildcardModelSuffix(pattern, model)
	if !ok {
		return "", false
	}
	resolved, ok := ResolveTargetModel(pattern, suffix)
	if !ok || resolved != model {
		return "", false
	}
	return suffix, true
}

func sortWildcardRoutes(wildcards []wildcardRoute) {
	slices.SortFunc(wildcards, func(a, b wildcardRoute) int {
		if len(a.prefix) != len(b.prefix) {
			if len(a.prefix) > len(b.prefix) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.slug, b.slug)
	})
}
