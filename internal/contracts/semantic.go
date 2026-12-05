package contracts

import (
	"maps"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

type SemanticBinding struct {
	Provider              connectors.Config
	Profile               connectors.Profile
	Headers               http.Header
	Query                 url.Values
	Native                bool
	Evidence              string
	SkipGeminiSSESelector bool
}

func BindSemantic(binding SemanticBinding) (connectors.Config, []oif.Disposition, error) {
	config := binding.Provider
	config.SemanticHeaders = maps.Clone(config.SemanticHeaders)
	config.QuerySettings = maps.Clone(config.QuerySettings)
	if config.SemanticHeaders == nil {
		config.SemanticHeaders = map[string]string{}
	}
	if config.QuerySettings == nil {
		config.QuerySettings = map[string]string{}
	}
	receipts := []oif.Disposition{}
	known := map[string]bool{"Anthropic-Version": true, "Anthropic-Beta": true, "Openai-Beta": true}
	seen := map[string]bool{}
	for name, values := range binding.Headers {
		name = textproto.CanonicalMIMEHeaderKey(name)
		if name == "Idempotency-Key" || name == "X-Idempotency-Key" {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "upstream_idempotency", "The caller requested an upstream idempotency contract that this profile has not qualified.")
		}
		if connectors.IsServingIdentityHeader(name) {
			return connectors.Config{}, nil, semanticError("resource_affinity", "/headers", "serving_header", "Caller serving or tenant headers cannot override the published serving identity.")
		}
		if name == "Openai-Version" || name == "Api-Version" || strings.HasPrefix(name, "X-Amzn-Bedrock-") {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "native_semantic_header", "A native semantic header has no admitted mapping in this profile.")
		}
		if !known[name] {
			continue
		}
		if seen[name] || len(values) != 1 || !binding.Native {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_header", "A caller semantic header has no unambiguous mapping in the selected profile.")
		}
		if len(values[0]) > 2048 || !httpguts.ValidHeaderFieldValue(values[0]) {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_configuration", "Caller semantic settings are malformed or outside the profile revision.")
		}
		seen[name] = true
		if handled, err := binding.Profile.BindIngressSemanticHeader(name, values[0]); handled {
			if err != nil {
				return connectors.Config{}, nil, semanticError("target_capability", "/headers/Anthropic-Version", "hosting_api_revision", "The caller API revision has no qualified binding to the selected hosting profile.")
			}
			receipts = append(receipts, oif.Disposition{Field: "/headers/Anthropic-Version", Disposition: "mapped", Rule: "hosting_api_revision", Evidence: binding.Evidence})
			continue
		}
		if !slices.Contains(binding.Profile.SemanticHeaders, name) || name == "Anthropic-Version" && values[0] != binding.Profile.DialectRevision {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_header", "A caller semantic header has no unambiguous mapping in the selected profile.")
		}
		for configured, value := range config.SemanticHeaders {
			if strings.EqualFold(configured, name) {
				if value != values[0] {
					return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_header_conflict", "A caller semantic header conflicts with the published profile.")
				}
				delete(config.SemanticHeaders, configured)
			}
		}
		config.SemanticHeaders[name] = values[0]
		receipts = append(receipts, oif.Disposition{Field: "/headers/" + name, Disposition: "preserved", Rule: "caller_semantic_header", Evidence: binding.Evidence})
	}
	for name, values := range binding.Query {
		if binding.SkipGeminiSSESelector && name == "alt" && len(values) == 1 && values[0] == "sse" {
			continue
		}
		if len(values) != 1 || !binding.Native || !slices.Contains(binding.Profile.QuerySettings, name) {
			return connectors.Config{}, nil, semanticError("target_capability", "/query", "semantic_query", "A caller query setting has no mapping in the selected profile.")
		}
		if len(values[0]) > 2048 || !httpguts.ValidHeaderFieldValue(values[0]) || name == "$xgafv" && values[0] != "1" && values[0] != "2" || name == "api-version" && values[0] != config.APIVersion {
			return connectors.Config{}, nil, semanticError("target_capability", "/query", "semantic_configuration", "Caller semantic settings are malformed or outside the profile revision.")
		}
		if value, present := config.QuerySettings[name]; present && value != values[0] {
			return connectors.Config{}, nil, semanticError("target_capability", "/query", "semantic_query_conflict", "A caller query setting conflicts with the published profile.")
		}
		config.QuerySettings[name] = values[0]
		receipts = append(receipts, oif.Disposition{Field: "/query/" + name, Disposition: "preserved", Rule: "caller_semantic_query", Evidence: binding.Evidence})
	}
	for name := range binding.Provider.SemanticHeaders {
		if !seen[http.CanonicalHeaderKey(name)] {
			receipts = append(receipts, oif.Disposition{Field: "/headers/" + http.CanonicalHeaderKey(name), Disposition: "introduced", Rule: "profile_semantic_header", Evidence: binding.Evidence})
		}
	}
	for name := range binding.Provider.QuerySettings {
		if _, present := binding.Query[name]; !present {
			receipts = append(receipts, oif.Disposition{Field: "/query/" + name, Disposition: "introduced", Rule: "profile_semantic_query", Evidence: binding.Evidence})
		}
	}
	if binding.Profile.Hosting == "direct-anthropic" && !seen["Anthropic-Version"] {
		receipts = append(receipts, oif.Disposition{Field: "/headers/Anthropic-Version", Disposition: "introduced", Rule: "profile_api_revision", Evidence: binding.Evidence})
	}
	return config, receipts, nil
}

func semanticError(code, field, requirement, message string) error {
	return &oif.Incompatibility{Code: code, Field: field, Requirement: requirement, Message: message}
}
