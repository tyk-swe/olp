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
	Provider                 connectors.Config
	Profile                  connectors.Profile
	Headers                  http.Header
	Query                    url.Values
	Native                   bool
	Evidence                 string
	SkipGeminiStreamSelector bool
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
		if connectors.IsServingIdentityHeader(name) {
			receipts = append(receipts, oif.Disposition{Field: "/headers/" + name, Disposition: "dropped", Rule: "serving_header", Evidence: binding.Evidence})
			continue
		}
		if name == "Idempotency-Key" || name == "X-Idempotency-Key" || name == "Openai-Version" || name == "Api-Version" || strings.HasPrefix(name, "X-Amzn-Bedrock-") {
			continue
		}
		if !known[name] {
			continue
		}
		if seen[name] || !binding.Native {
			continue
		}
		joined := strings.Join(values, ",")
		if len(joined) > 2048 || !httpguts.ValidHeaderFieldValue(joined) {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_configuration", "Caller semantic settings are malformed or outside the profile revision.")
		}
		seen[name] = true
		if handled, err := binding.Profile.BindIngressSemanticHeader(name, joined); handled {
			if err != nil {
				return connectors.Config{}, nil, semanticError("target_capability", "/headers/Anthropic-Version", "hosting_api_revision", "The caller API revision has no qualified binding to the selected hosting profile.")
			}
			receipts = append(receipts, oif.Disposition{Field: "/headers/Anthropic-Version", Disposition: "mapped", Rule: "hosting_api_revision", Evidence: binding.Evidence})
			continue
		}
		if !slices.Contains(binding.Profile.SemanticHeaders, name) {
			continue
		}
		if name == "Anthropic-Version" && joined != binding.Profile.DialectRevision {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_header", "A caller semantic header has no unambiguous mapping in the selected profile.")
		}
		merged := joined
		for configured, value := range config.SemanticHeaders {
			if strings.EqualFold(configured, name) {
				if name == "Anthropic-Beta" {
					merged = mergeBetaTokens(value, joined)
				} else if value != joined {
					return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_header_conflict", "A caller semantic header conflicts with the published profile.")
				}
				delete(config.SemanticHeaders, configured)
			}
		}
		if len(merged) > 2048 {
			return connectors.Config{}, nil, semanticError("target_capability", "/headers", "semantic_configuration", "Caller semantic settings exceed the header size limit.")
		}
		config.SemanticHeaders[name] = merged
		disposition := "preserved"
		rule := "caller_semantic_header"
		if name == "Anthropic-Beta" && binding.Profile.Hosting == "bedrock-anthropic-invoke" {
			disposition = "mapped"
			rule = "hosting_beta_body"
		}
		receipts = append(receipts, oif.Disposition{Field: "/headers/" + name, Disposition: disposition, Rule: rule, Evidence: binding.Evidence})
	}
	for name, values := range binding.Query {
		if binding.SkipGeminiStreamSelector && name == "alt" && len(values) == 1 && (values[0] == "sse" || values[0] == "json") {
			continue
		}
		if !binding.Native || !slices.Contains(binding.Profile.QuerySettings, name) {
			continue
		}
		if len(values) != 1 || len(values[0]) > 2048 || !httpguts.ValidHeaderFieldValue(values[0]) || name == "$xgafv" && values[0] != "1" && values[0] != "2" || name == "api-version" && values[0] != config.APIVersion {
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

func mergeBetaTokens(lists ...string) string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range lists {
		for token := range strings.SplitSeq(raw, ",") {
			token = strings.TrimSpace(token)
			if token == "" || seen[token] {
				continue
			}
			seen[token] = true
			out = append(out, token)
		}
	}
	return strings.Join(out, ",")
}

func semanticError(code, field, requirement, message string) error {
	return &oif.Incompatibility{Code: code, Field: field, Requirement: requirement, Message: message}
}
