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

	// Updating an existing OpenAPI server without supplying a new openapi block keeps its saved binding & catalog.
	if previous != nil && in.OpenAPI == nil {
		endpoint := previous.Endpoint
		if in.Present("endpoint") && strings.TrimSpace(in.Endpoint) != "" {
			validated, err := s.egress.ValidateEndpoint(strings.TrimSpace(in.Endpoint))
			if err != nil {
				return "", nil, nil, problem.Invalid("endpoint", "The MCP endpoint is not permitted by provider egress policy.")
			}
			endpoint = strings.TrimRight(validated.String(), "/")
		}
		return endpoint, previous.OpenAPI.Clone(), previous.Catalog, nil
	}

	if in.OpenAPI == nil {
		return "", nil, nil, problem.Invalid("openapi", "Supply an OpenAPI specification or spec_url for openapi transport.")
	}

	spec := strings.TrimSpace(in.OpenAPI.Spec)
	specURL := strings.TrimSpace(in.OpenAPI.SpecURL)
	baseURL := strings.TrimSpace(in.OpenAPI.BaseURL)
	if baseURL == "" && strings.TrimSpace(in.Endpoint) != "" {
		baseURL = strings.TrimSpace(in.Endpoint)
	}

	// On update, if neither spec nor spec_url is provided, either re-fetch the previous spec_url or update base_url in place.
	if spec == "" && specURL == "" && previous != nil && previous.OpenAPI != nil {
		if previous.OpenAPI.SpecURL != "" {
			specURL = previous.OpenAPI.SpecURL
		} else {
			if baseURL == "" {
				baseURL = previous.Endpoint
			}
			validated, err := s.egress.ValidateEndpoint(baseURL)
			if err != nil {
				return "", nil, nil, problem.Invalid("openapi.base_url", "The OpenAPI base URL is not permitted by provider egress policy.")
			}
			endpoint := strings.TrimRight(validated.String(), "/")
			binding := previous.OpenAPI.Clone()
			binding.BaseURL = strings.TrimSpace(in.OpenAPI.BaseURL)
			catalog, err := upstream.CertifyOptions(ctx, s.egress, endpoint, credential, upstream.TransportOptions{
				Transport: routing.MCPOpenAPI,
				OpenAPI:   binding,
			})
			if err != nil {
				return "", nil, nil, problem.Fail(422, "mcp_certification_failed", "The OpenAPI tool catalog certification failed.")
			}
			return endpoint, binding, catalog, nil
		}
	}

	compiled, err := openapi.LoadAndCompile(ctx, s.egress, openapi.Options{
		Spec:            spec,
		SpecURL:         specURL,
		BaseURL:         baseURL,
		AllowOperations: in.OpenAPI.AllowOperations,
		BlockOperations: in.OpenAPI.BlockOperations,
		ToolOverrides:   in.OpenAPI.ToolOverrides,
		Credential:      credential,
		Timeout:         15 * time.Second,
	})
	if err != nil {
		return "", nil, nil, mapCompileError(err)
	}

	catalog, err := upstream.CertifyOptions(ctx, s.egress, compiled.BaseURL, credential, upstream.TransportOptions{
		Transport: routing.MCPOpenAPI,
		OpenAPI:   compiled.Binding,
	})
	if err != nil {
		return "", nil, nil, problem.Fail(422, "mcp_certification_failed", "The compiled OpenAPI tool catalog failed certification.")
	}
	return compiled.BaseURL, compiled.Binding, catalog, nil
}
