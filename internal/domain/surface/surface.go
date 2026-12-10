// Package surface classifies public request paths. Admission, the gateway's
// error shapes and credential locations, and the console fallback all read
// this one table, so an inference path can neither be admitted as management
// traffic nor answered by the console.
package surface

import (
	"net/url"
	"slices"
	"strings"
)

type Surface struct {
	// Name selects the error envelope and credential locations: openai,
	// anthropic, gemini, bedrock, or management.
	Name string
	// Inference is true for model traffic, which takes the inference pool.
	Inference bool
}

func managementSurface() Surface { return Surface{Name: "management"} }

// Prefix is a public path prefix the console must never answer.
type Prefix struct {
	Path    string
	Surface Surface
	// GatewayCatchAll marks prefixes whose unknown paths the gateway answers
	// itself wherever it is mounted.
	GatewayCatchAll bool
	// ManagementCatchAll is mounted by the control server instead of the
	// generic reserved-prefix handler.
	ManagementCatchAll bool
}

var prefixes = []Prefix{
	{Path: "/mcp", Surface: Surface{Name: "openai", Inference: true}},
	{Path: "/mcp/", Surface: Surface{Name: "openai", Inference: true}},
	{Path: "/a2a/", Surface: Surface{Name: "management", Inference: true}},
	{Path: "/code/", Surface: Surface{Name: "openai", Inference: true}},
	{Path: "/v1/", Surface: Surface{Name: "openai", Inference: true}, GatewayCatchAll: true},
	{Path: "/native/", Surface: Surface{Name: "openai", Inference: true}},
	{Path: "/anthropic/", Surface: Surface{Name: "anthropic", Inference: true}},
	{Path: "/gemini/", Surface: Surface{Name: "gemini", Inference: true}},
	// Gemini Live clients connect to the root WebSocket path.
	{Path: "/ws/", Surface: Surface{Name: "gemini", Inference: true}},
	{Path: "/bedrock/", Surface: Surface{Name: "bedrock", Inference: true}, GatewayCatchAll: true},
	{Path: "/api/", Surface: managementSurface()},
	{Path: "/scim/", Surface: managementSurface(), ManagementCatchAll: true},
	{Path: "/v1beta/", Surface: managementSurface()},
	{Path: "/openai/", Surface: managementSurface()},
	{Path: "/health/", Surface: managementSurface()},
	{Path: "/metrics", Surface: managementSurface()},
}

// Of classifies a request path. A code route's Anthropic Messages paths speak
// the anthropic surface, as Claude Code and Anthropic SDKs expect.
func Of(path string) Surface {
	if rest, ok := strings.CutPrefix(path, "/code/"); ok {
		if _, operation, ok := strings.Cut(rest, "/"); ok && (operation == "v1/messages" || strings.HasPrefix(operation, "v1/messages/")) {
			return Surface{Name: "anthropic", Inference: true}
		}
	}
	for _, prefix := range prefixes {
		if path == prefix.Path || strings.HasSuffix(prefix.Path, "/") && strings.HasPrefix(path, prefix.Path) {
			return prefix.Surface
		}
	}
	return managementSurface()
}

// Reserved lists every prefix the console must never answer.
func Reserved() []Prefix { return slices.Clone(prefixes) }

// StripNonSemanticQuery removes surface-carried ingress query parameters that
// do not represent upstream API semantics. Returns a non-empty badParam and
// message when a surface parameter is malformed.
func StripNonSemanticQuery(surfaceName string, query url.Values) (badParam, message string) {
	switch surfaceName {
	case "gemini":
		keys, present := query["key"]
		if !present {
			return "", ""
		}
		if len(keys) != 1 || keys[0] == "" {
			return "key", "Provide one non-empty API key query parameter."
		}
		delete(query, "key")
	case "anthropic":
		if values := query["beta"]; len(values) == 1 && values[0] == "true" {
			delete(query, "beta")
		}
	}
	return "", ""
}

const MaxBodyBytes int64 = 1 << 30

func ValidBodyLimit(value *int64) bool { return value == nil || *value > 0 && *value <= MaxBodyBytes }

func LowerBodyLimit(installation int64, route *int64) int64 {
	if route != nil && *route > 0 {
		return min(installation, *route)
	}
	return installation
}
