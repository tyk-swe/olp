package registration

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/openapi"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type OpenAPIInput struct {
	Spec            string                                `json:"spec,omitempty"`
	SpecURL         string                                `json:"spec_url,omitempty"`
	BaseURL         string                                `json:"base_url,omitempty"`
	AllowOperations []string                              `json:"allow_operations,omitempty"`
	BlockOperations []string                              `json:"block_operations,omitempty"`
	ToolOverrides   map[string]routing.MCPOpenAPIOverride `json:"tool_overrides,omitempty"`
}

// Reject misspelled allowlists instead of exposing the whole API.
func (o *OpenAPIInput) UnmarshalJSON(raw []byte) error {
	type input OpenAPIInput
	return oif.DecodeStrictUseNumber(raw, (*input)(o))
}

func (o *OpenAPIInput) Clone() *OpenAPIInput {
	if o == nil {
		return nil
	}
	return &OpenAPIInput{
		Spec:            o.Spec,
		SpecURL:         o.SpecURL,
		BaseURL:         o.BaseURL,
		AllowOperations: slices.Clone(o.AllowOperations),
		BlockOperations: slices.Clone(o.BlockOperations),
		ToolOverrides:   maps.Clone(o.ToolOverrides),
	}
}

type openAPIPreviewRequest struct {
	Spec       string          `json:"spec,omitempty"`
	SpecURL    string          `json:"spec_url,omitempty"`
	BaseURL    string          `json:"base_url,omitempty"`
	Credential json.RawMessage `json:"credential,omitempty"`
}

type openAPIPreviewResponse struct {
	BaseURL    string                        `json:"base_url"`
	Operations []routing.MCPOpenAPIOperation `json:"operations"`
}

func mapCompileError(err error) error {
	if ce, ok := errors.AsType[*openapi.CompileError](err); ok {
		return problem.Invalid(ce.Field, ce.Message)
	}
	return problem.Invalid("openapi", err.Error())
}

func (s *Server) previewOpenAPISpec(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	if s.egress == nil {
		return httpkit.Reply{}, problem.Fail(503, "egress_policy_unavailable", "OpenAPI preview requires provider egress policy.")
	}
	var in openAPIPreviewRequest
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	material, err := secrets.ParseBearer(in.Credential)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("credential", err.Error())
	}
	defer clear(material)

	compiled, err := openapi.LoadAndCompile(r.Context(), s.egress, openapi.Options{
		Spec:       in.Spec,
		SpecURL:    in.SpecURL,
		BaseURL:    in.BaseURL,
		Credential: material,
		Timeout:    15 * time.Second,
	})
	if err != nil {
		return httpkit.Reply{}, mapCompileError(err)
	}
	return httpkit.Detail(openAPIPreviewResponse{
		BaseURL:    compiled.BaseURL,
		Operations: compiled.Binding.Operations,
	}, ""), nil
}

func (s *Server) compileOpenAPIForWrite(ctx context.Context, in Input, previous *Definition, credential []byte) (string, *routing.MCPOpenAPIBinding, *upstream.Catalog, error) {
	if s.egress == nil {
		return "", nil, nil, problem.Fail(503, "egress_policy_unavailable", "Certification requires provider egress policy.")
	}

	source := in.OpenAPI
	if source == nil {
		source = &OpenAPIInput{}
	}
	baseURL := strings.TrimSpace(source.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(in.Endpoint)
	}
	spec, specURL := strings.TrimSpace(source.Spec), strings.TrimSpace(source.SpecURL)
	var binding *routing.MCPOpenAPIBinding
	if spec == "" && specURL == "" && previous != nil && previous.OpenAPI != nil {
		if in.OpenAPI != nil && previous.OpenAPI.SpecURL != "" {
			specURL = previous.OpenAPI.SpecURL
		} else {
			binding = previous.OpenAPI.Clone()
			if baseURL == "" {
				baseURL = previous.Endpoint
			}
			validated, err := s.egress.ValidateEndpoint(baseURL)
			if err != nil || validated.RawQuery != "" || validated.ForceQuery {
				return "", nil, nil, problem.Invalid("openapi.base_url", "Use an egress-permitted base URL without a query string.")
			}
			baseURL = validated.String()
			binding.BaseURL = baseURL
			if source.ToolOverrides != nil && !maps.Equal(source.ToolOverrides, binding.ToolOverrides) {
				return "", nil, nil, problem.Invalid("openapi.tool_overrides", "Upload the specification to edit tool overrides.")
			}
			if source.AllowOperations != nil || source.BlockOperations != nil {
				if err := openapi.SelectSaved(binding, source.AllowOperations, source.BlockOperations); err != nil {
					return "", nil, nil, mapCompileError(err)
				}
			}
		}
	}
	if binding == nil {
		opts := openapi.Options{Spec: spec, SpecURL: specURL, BaseURL: baseURL,
			AllowOperations: source.AllowOperations, BlockOperations: source.BlockOperations,
			ToolOverrides: source.ToolOverrides, Credential: credential, Timeout: 15 * time.Second}
		if previous != nil && previous.OpenAPI != nil && specURL != "" && specURL == previous.OpenAPI.SpecURL {
			// An unrelated edit must not broaden a remote registration.
			if opts.AllowOperations == nil {
				opts.AllowOperations = previous.OpenAPI.AllowOperations
			}
			if opts.BlockOperations == nil {
				opts.BlockOperations = previous.OpenAPI.BlockOperations
			}
			if opts.ToolOverrides == nil {
				opts.ToolOverrides = previous.OpenAPI.ToolOverrides
			}
		}
		if specURL != "" && baseURL == "" && in.OAuth != nil {
			return "", nil, nil, problem.Invalid("openapi.base_url", "Set an explicit API base URL to use OAuth with a remote specification.")
		}
		compiled, err := openapi.LoadAndCompile(ctx, s.egress, opts)
		if err != nil {
			return "", nil, nil, mapCompileError(err)
		}
		baseURL, binding = compiled.BaseURL, compiled.Binding
	}
	catalog, err := upstream.CertifyOptions(ctx, s.egress, baseURL, credential, upstream.TransportOptions{
		Transport: routing.MCPOpenAPI, OpenAPI: binding,
	})
	if err != nil {
		return "", nil, nil, problem.Fail(422, "mcp_certification_failed", "The compiled OpenAPI tool catalog failed certification.")
	}
	return baseURL, binding, catalog, nil
}
