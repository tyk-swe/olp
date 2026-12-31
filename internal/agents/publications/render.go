package publications

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

type renderRequest struct {
	Revision    string                     `json:"revision,omitempty"`
	Label       string                     `json:"label,omitempty"`
	AffinityKey string                     `json:"affinity_key,omitempty"`
	Variables   map[string]json.RawMessage `json:"variables,omitempty"`
	Format      string                     `json:"format,omitempty"`
}

type renderResponse struct {
	PublicationID     string               `json:"publication_id"`
	RevisionID        string               `json:"revision_id"`
	Digest            string               `json:"digest"`
	Label             string               `json:"label,omitempty"`
	Format            prompts.RenderFormat `json:"format"`
	System            *string              `json:"system,omitempty"`
	Messages          []prompts.Message    `json:"messages"`
	DefaultParameters *prompts.Parameters  `json:"default_parameters,omitempty"`
	Temperature       *float64             `json:"temperature,omitempty"`
	TopP              *float64             `json:"top_p,omitempty"`
	MaxTokens         *int64               `json:"max_tokens,omitempty"`
}

func (s *Server) render(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return renderWith(r, s.access.Pool, p, prompts.MaxTemplateBytes)
}

func renderWith(r *http.Request, q database.Queryer, p authz.Principal, renderLimit int64) (httpkit.Reply, error) {
	d, err := visibleWith(r, q, p, "prompt")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if d.Retired {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "publication_retired", "Retired prompt publications cannot be rendered.")
	}

	var req renderRequest
	// The body is optional; the server wraps even an empty one in a reader.
	if r.ContentLength != 0 {
		if err := httpkit.DecodeUnique(r, &req); err != nil {
			return httpkit.Reply{}, err
		}
	}

	req.Revision = strings.TrimSpace(req.Revision)
	req.Label = strings.TrimSpace(req.Label)
	req.Format = strings.TrimSpace(req.Format)

	if req.Revision != "" && req.Label != "" {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_request", "Specify either revision or label, not both.")
	}
	format, ok := prompts.ParseRenderFormat(req.Format)
	if !ok {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_parameter", "Format must be canonical, openai, or anthropic.")
	}
	if req.Label != "" && req.Label != "production" && req.Label != "staging" {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_parameter", "Label must be production or staging.")
	}
	if req.Revision != "" && !ids.Valid(req.Revision) {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_identifier", "Revision must be a valid UUID.")
	}

	var revisionID string
	switch {
	case req.Revision != "":
		revisionID = req.Revision
	case req.Label != "":
		labels, err := LoadPromptLabels(r.Context(), q, d.ID)
		if err != nil {
			return httpkit.Reply{}, err
		}
		// Without a key, spread calls by weight as the gateway does by request ID.
		affinity := req.AffinityKey
		if affinity == "" {
			affinity = ids.New()
		}
		target, found := routing.SelectWeightedPromptTarget(d.ID, req.Label, labels[req.Label], []byte(affinity))
		if !found {
			return httpkit.Reply{}, problem.Fail(http.StatusNotFound, "not_found", "The requested prompt label has no assigned revision.")
		}
		revisionID = target.RevisionID
	default:
		if d.RevisionID == nil || *d.RevisionID == "" {
			return httpkit.Reply{}, problem.Fail(http.StatusNotFound, "not_found", "This prompt has no published revision.")
		}
		revisionID = *d.RevisionID
	}

	rev, err := LoadRevision(r.Context(), q, d.ID, revisionID)
	if err != nil {
		return httpkit.Reply{}, mapConflict(err)
	}
	if rev.Definition.Prompt == nil {
		return httpkit.Reply{}, problem.Fail(http.StatusNotFound, "not_found", "The requested prompt revision has no prompt definition.")
	}

	if renderLimit <= 0 {
		renderLimit = prompts.MaxTemplateBytes
	}
	rendered, err := rev.Definition.Prompt.RenderJSONMessages(req.Variables, renderLimit)
	if errors.Is(err, prompts.ErrRenderTooLarge) {
		return httpkit.Reply{}, problem.Fail(http.StatusRequestEntityTooLarge, "request_too_large", "Rendered prompt exceeds the maximum allowed size.")
	}
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_prompt", describeVariableError(rev.Definition.Prompt.VariableSchema, req.Variables))
	}

	shaped, err := prompts.ShapeRendered(format, rendered, rev.Definition.Prompt.DefaultParameters)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_parameter", err.Error())
	}

	return httpkit.OK(renderResponse{
		PublicationID:     rev.PublicationID,
		RevisionID:        rev.ID,
		Digest:            rev.Digest,
		Label:             req.Label,
		Format:            format,
		System:            shaped.System,
		Messages:          shaped.Messages,
		DefaultParameters: shaped.DefaultParameters,
		Temperature:       shaped.Temperature,
		TopP:              shaped.TopP,
		MaxTokens:         shaped.MaxTokens,
	}), nil
}

func describeVariableError(schema *prompts.VariableSchema, vars map[string]json.RawMessage) string {
	if schema == nil {
		return "Prompt definition has an invalid variable schema."
	}
	for name := range schema.Properties {
		raw, ok := vars[name]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if !json.Valid(raw) || len(trimmed) == 0 || trimmed[0] == '{' || trimmed[0] == '[' {
			return fmt.Sprintf("Variable %q must be a JSON scalar (string, number, boolean, or null), not an object or array.", name)
		}
	}
	for _, required := range schema.Required {
		if _, ok := vars[required]; !ok {
			return fmt.Sprintf("Missing required variable %q.", required)
		}
	}
	return "Prompt variables do not match the published variable schema."
}
