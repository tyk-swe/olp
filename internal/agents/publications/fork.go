package publications

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type forkRequest struct {
	ProjectID    string  `json:"project_id"`
	Name         string  `json:"name,omitempty"`
	CollectionID *string `json:"collection_id,omitempty"`
	RevisionID   *string `json:"revision_id,omitempty"`
}

func normalizeForkRequest(req forkRequest) (forkRequest, error) {
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Name = strings.TrimSpace(req.Name)
	if !ids.Valid(req.ProjectID) {
		return forkRequest{}, problem.Invalid("project_id", "Choose a target project.")
	}
	if req.Name != "" && (len(req.Name) > 100 || strings.ContainsAny(req.Name, "\x00\r\n")) {
		return forkRequest{}, problem.Invalid("name", "Use 1-100 characters.")
	}
	if req.CollectionID != nil {
		trimmed := strings.TrimSpace(*req.CollectionID)
		if trimmed == "" {
			req.CollectionID = nil
		} else {
			if !ids.Valid(trimmed) {
				return forkRequest{}, problem.Invalid("collection_id", "Use a valid collection UUID.")
			}
			req.CollectionID = &trimmed
		}
	}
	if req.RevisionID != nil {
		trimmed := strings.TrimSpace(*req.RevisionID)
		if trimmed == "" {
			req.RevisionID = nil
		} else {
			if !ids.Valid(trimmed) {
				return forkRequest{}, problem.Invalid("revision_id", "Use a valid revision UUID.")
			}
			req.RevisionID = &trimmed
		}
	}
	return req, nil
}

func (s *Server) forkPrompt(r *http.Request) (httpkit.Reply, error) {
	if _, err := httpkit.IDParam(r, "publication_id"); err != nil {
		return httpkit.Reply{}, err
	}
	var req forkRequest
	if err := httpkit.DecodeUnique(r, &req); err != nil {
		return httpkit.Reply{}, err
	}
	req, err := normalizeForkRequest(req)
	if err != nil {
		return httpkit.Reply{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.Change("publication_limit", req.ProjectID).InProject(&req.ProjectID)
	return access.Mutate(s.access, r, plan, body, func(tx pgx.Tx, principal authz.Principal) (*agent.Publication, error) {
		if err := s.access.RequireProject(r.Context(), tx, principal, &req.ProjectID); err != nil {
			return nil, err
		}
		return visibleWith(r, tx, principal, "prompt")
	}, func(tx pgx.Tx, principal authz.Principal, source *agent.Publication) (httpkit.Reply, access.Event, error) {
		if source.Retired {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "publication_retired", "Retired prompts cannot be forked.")
		}
		var sourcePrompt *prompts.Definition
		var sourceRevisionID *string
		if req.RevisionID != nil {
			rev, err := LoadRevision(r.Context(), tx, source.ID, *req.RevisionID)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, mapConflict(err)
			}
			if rev.Definition.Prompt == nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("revision_id", "The selected revision has no prompt definition.")
			}
			sourcePrompt = rev.Definition.Prompt
			revID := rev.ID
			sourceRevisionID = &revID
		} else if source.RevisionID != nil && *source.RevisionID != "" {
			rev, err := LoadRevision(r.Context(), tx, source.ID, *source.RevisionID)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, mapConflict(err)
			}
			if rev.Definition.Prompt != nil {
				sourcePrompt = rev.Definition.Prompt
			} else {
				sourcePrompt = source.Draft.Prompt
			}
			revID := rev.ID
			sourceRevisionID = &revID
		} else {
			sourcePrompt = source.Draft.Prompt
		}
		if sourcePrompt == nil {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("prompt", "Source prompt has no prompt definition.")
		}

		name := req.Name
		if name == "" {
			name = source.Name
		}
		draft := agent.Draft{
			ProjectID: req.ProjectID,
			Name:      name,
			Prompt:    sourcePrompt,
		}
		next, err := SaveDraft(r.Context(), tx, principal.UserID(), nil, "prompt", draft, s.egress)
		if err != nil {
			if database.IsUniqueViolation(err) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "publication_exists", "Choose an unused name in this project.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		if req.CollectionID != nil {
			if err := SetPromptCollection(r.Context(), tx, &next, req.CollectionID); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		sourcePubID := source.ID
		if _, err := tx.Exec(r.Context(), `UPDATE olp.agent_publications SET source_publication_id=$2,source_revision_id=$3 WHERE id=$1`, next.ID, sourcePubID, sourceRevisionID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		next.SourcePublicationID = &sourcePubID
		next.SourceRevisionID = sourceRevisionID
		next.Labels = map[string][]agent.PromptLabelTarget{}

		reply := publicationReply(next, "create")
		return reply, access.Event{Action: "prompt.fork", Resource: "prompt", ID: next.ID, Project: &next.ProjectID}, nil
	})
}
