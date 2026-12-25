package ids

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	RetrievalBedrock = "bedrock_knowledge_base"
	RetrievalVertex  = "vertex_rag"
	RetrievalAzure   = "azure_ai_search"
)

var (
	sha256Hex          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	routeSlug          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$`)
	selectorID         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	knowledgeBaseID    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	corpusName         = regexp.MustCompile(`^projects/[A-Za-z0-9_-]+/locations/[a-z0-9-]+/ragCorpora/[A-Za-z0-9_-]+$`)
	searchIndexName    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)
	toolAliasPattern   = regexp.MustCompile(`^t_[a-f0-9]{32}_[a-f0-9]{32}$`)
	meteredToolPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	executableName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func New() string { return uuid.Must(uuid.NewV7()).String() }

func Valid(raw string) bool {
	id, err := uuid.Parse(raw)
	return err == nil && id != uuid.Nil
}

func ValidOrNil(raw string) bool {
	_, err := uuid.Parse(raw)
	return err == nil
}

func Parse(value string) (string, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return "", problem.Invalid("id", "Use a valid UUID.")
	}
	return id.String(), nil
}

func ParseAll(values []string) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	out := make([]string, len(values))
	for i, raw := range values {
		parsed, err := Parse(raw)
		if err != nil {
			return nil, err
		}
		out[i] = parsed
	}
	return out, nil
}

func ParseOptional(value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	parsed, err := Parse(*value)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

// ParseProject normalizes an optional project_id, so project lookups,
// ownership comparisons and idempotency fingerprints see one spelling.
func ParseProject(value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	id, err := uuid.Parse(*value)
	if err != nil {
		return nil, problem.Invalid("project_id", "Use a valid UUID.")
	}
	formatted := id.String()
	return &formatted, nil
}

func ValidSHA256(value string) bool { return sha256Hex.MatchString(value) }

func ValidPluginDigest(value string) bool { return sha256Hex.MatchString(value) }

func ValidRouteSlug(value string) bool {
	if len(value) > 256 {
		return false
	}
	if prefix, ok := strings.CutSuffix(value, "/*"); ok {
		return routeSlug.MatchString(prefix)
	}
	return routeSlug.MatchString(value)
}

// IsWildcardRouteSlug reports whether value is a valid trailing-wildcard prefix
// route slug (e.g. "anthropic/*").
func IsWildcardRouteSlug(value string) bool {
	return strings.HasSuffix(value, "/*") && ValidRouteSlug(value)
}

// WildcardRoutePrefix returns the literal prefix including the trailing slash
// (e.g. "anthropic/") when value is a valid wildcard route slug.
func WildcardRoutePrefix(value string) (string, bool) {
	if !IsWildcardRouteSlug(value) {
		return "", false
	}
	return strings.TrimSuffix(value, "*"), true
}

// ValidModelSuffix reports whether value is a safe, non-empty concrete model
// suffix extracted from a wildcard route match. It rejects empty strings,
// wildcards, path traversal segments, and characters outside valid model IDs.
func ValidModelSuffix(value string) bool {
	if !routeSlug.MatchString(value) {
		return false
	}
	if strings.Contains(value, "..") || strings.Contains(value, "//") || strings.HasSuffix(value, "/") {
		return false
	}
	for segment := range strings.SplitSeq(value, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// ValidUpstreamModelPattern reports whether value is a valid upstream model
// template for a wildcard route target (either "*" or a pattern with a single
// "*" placeholder and safe literal segments).
func ValidUpstreamModelPattern(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	if value == "*" {
		return true
	}
	if strings.Count(value, "*") != 1 {
		return false
	}
	if strings.Contains(value, "..") || strings.Contains(value, "//") {
		return false
	}
	// Substitute a safe placeholder to verify all surrounding characters and segments.
	probe := strings.Replace(value, "*", "m", 1)
	return ValidModelSuffix(probe)
}

// RouteSlugMatches reports whether an allowlist pattern matches a route slug.
// Exact slugs match literally; wildcard patterns ("prefix/*") match both the
// wildcard slug itself and any concrete slug under "prefix/" with a valid suffix.
func RouteSlugMatches(pattern, slug string) bool {
	if pattern == slug {
		return true
	}
	prefix, ok := WildcardRoutePrefix(pattern)
	if !ok {
		return false
	}
	suffix, matched := strings.CutPrefix(slug, prefix)
	return matched && ValidModelSuffix(suffix)
}

func ValidSelectorID(value string) bool { return selectorID.MatchString(value) }

func ValidRetrievalResource(backend, resource string) bool {
	switch backend {
	case RetrievalBedrock:
		return knowledgeBaseID.MatchString(resource)
	case RetrievalVertex:
		return corpusName.MatchString(resource)
	case RetrievalAzure:
		return searchIndexName.MatchString(resource)
	}
	return false
}

func ToolAlias(server, name string) string {
	digest := sha256.Sum256([]byte(name))
	return "t_" + strings.ReplaceAll(server, "-", "") + "_" + hex.EncodeToString(digest[:16])
}

func ValidToolAlias(value string) bool { return toolAliasPattern.MatchString(value) }

func ValidToolCatalogDigest(value string) bool { return sha256Hex.MatchString(value) }

func ValidExecutableDigest(value string) bool { return sha256Hex.MatchString(value) }

func ValidExecutable(value string) bool { return executableName.MatchString(value) }

func ValidMeteredTool(value string) bool { return meteredToolPattern.MatchString(value) }
