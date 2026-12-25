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
		return ValidWildcardModelSuffix(prefix)
	}
	return routeSlug.MatchString(value)
}

// IsWildcardRouteSlug reports whether value is a valid trailing-wildcard prefix
// route slug such as "anthropic/*".
func IsWildcardRouteSlug(value string) bool {
	return strings.HasSuffix(value, "/*") && ValidRouteSlug(value)
}

// WildcardRoutePrefix returns the literal prefix (including trailing slash,
// e.g. "anthropic/") for a valid wildcard route slug.
func WildcardRoutePrefix(value string) (string, bool) {
	if !IsWildcardRouteSlug(value) {
		return "", false
	}
	return strings.TrimSuffix(value, "*"), true
}

// ValidWildcardModelSuffix validates the dynamic model identifier captured by
// a trailing wildcard route, rejecting empty suffixes, path traversal, and
// characters outside valid upstream model identifiers.
func ValidWildcardModelSuffix(suffix string) bool {
	if len(suffix) == 0 || len(suffix) > 256 || !routeSlug.MatchString(suffix) {
		return false
	}
	if strings.HasSuffix(suffix, "/") || strings.Contains(suffix, "..") {
		return false
	}
	for segment := range strings.SplitSeq(suffix, "/") {
		if segment == "" || segment == "." {
			return false
		}
	}
	return true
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
