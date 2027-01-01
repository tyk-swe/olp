package publications

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type shareRequest struct {
	TargetProjectID      *string `json:"target_project_id,omitempty"`
	TargetOrganizationID *string `json:"target_organization_id,omitempty"`
}

func normalizeShareRequest(req shareRequest) (shareRequest, error) {
	if req.TargetProjectID != nil {
		trimmed := strings.TrimSpace(*req.TargetProjectID)
		if trimmed == "" {
			req.TargetProjectID = nil
		} else {
			req.TargetProjectID = &trimmed
		}
	}
	if req.TargetOrganizationID != nil {
		trimmed := strings.TrimSpace(*req.TargetOrganizationID)
		if trimmed == "" {
			req.TargetOrganizationID = nil
		} else {
			req.TargetOrganizationID = &trimmed
		}
	}
	hasProj := req.TargetProjectID != nil
	hasOrg := req.TargetOrganizationID != nil
	if hasProj == hasOrg {
		return shareRequest{}, problem.Invalid("target", "Specify either target_project_id or target_organization_id, not both.")
	}
	if hasProj && !ids.Valid(*req.TargetProjectID) {
		return shareRequest{}, problem.Invalid("target_project_id", "Use a valid project UUID.")
	}
	if hasOrg && !ids.Valid(*req.TargetOrganizationID) {
		return shareRequest{}, problem.Invalid("target_organization_id", "Use a valid organization UUID.")
	}
	return req, nil
}

// HasPromptShare reports whether principal p has a read-only share grant on publicationID
// via any of p's project or organization memberships.
func HasPromptShare(ctx context.Context, q database.Queryer, publicationID string, p authz.Principal) (bool, error) {
	if p.AllProjects {
		return false, nil
	}
	projectIDs := p.ProjectIDs()
	orgIDs := p.OrganizationIDs()
	if len(projectIDs) == 0 && len(orgIDs) == 0 {
		return false, nil
	}
	var shared bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.prompt_shares WHERE publication_id=$1 AND (target_project_id=ANY($2::uuid[]) OR target_organization_id=ANY($3::uuid[])))`, publicationID, projectIDs, orgIDs).Scan(&shared)
	return shared, err
}

func requirePromptOwnerManager(ctx context.Context, q database.Queryer, p authz.Principal, pubID string, lock bool) (*agent.Publication, error) {
	pub, err := Load(ctx, q, pubID, "prompt", lock)
	if err != nil {
		return nil, mapConflict(err)
	}
	if err := p.Project(&pub.ProjectID, authz.Change); err != nil {
		if errors.Is(err, problem.NotFound) && !pub.Retired {
			shared, shareErr := HasPromptShare(ctx, q, pub.ID, p)
			if shareErr != nil {
				return nil, shareErr
			}
			if shared {
				return nil, problem.Forbidden()
			}
		}
		return nil, err
	}
	return pub, nil
}

func (s *Server) listShares(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	pubID, err := httpkit.IDParam(r, "publication_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	pub, err := requirePromptOwnerManager(r.Context(), s.access.Pool, p, pubID, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.access.Pool.Query(r.Context(), `
		SELECT s.id::text, s.publication_id::text, s.target_project_id::text, s.target_organization_id::text,
		       COALESCE(pr.name, o.name, ''), s.created_by::text, s.created_at
		FROM olp.prompt_shares s
		LEFT JOIN olp.projects pr ON pr.id = s.target_project_id
		LEFT JOIN olp.organizations o ON o.id = s.target_organization_id
		WHERE s.publication_id = $1 AND s.id < $2
		ORDER BY s.id DESC
		LIMIT $3`, pub.ID, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items, collectErr := pgx.CollectRows(rows, func(row pgx.CollectableRow) (agent.PromptShare, error) {
		var item agent.PromptShare
		err := row.Scan(&item.ID, &item.PublicationID, &item.TargetProjectID, &item.TargetOrganizationID, &item.TargetName, &item.CreatedBy, &item.CreatedAt)
		return item, err
	})
	if collectErr != nil {
		return httpkit.Reply{}, collectErr
	}
	return httpkit.ListReplyBy(items, page, func(item agent.PromptShare) string { return item.ID }), rows.Err()
}

func (s *Server) createShare(r *http.Request) (httpkit.Reply, error) {
	pubID, err := httpkit.IDParam(r, "publication_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var req shareRequest
	if err := httpkit.DecodeUnique(r, &req); err != nil {
		return httpkit.Reply{}, err
	}
	req, err = normalizeShareRequest(req)
	if err != nil {
		return httpkit.Reply{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.ProjectRow("agent_publications", pubID)
	return access.Mutate(s.access, r, plan, body, func(tx pgx.Tx, principal authz.Principal) (*agent.Publication, error) {
		return requirePromptOwnerManager(r.Context(), tx, principal, pubID, true)
	}, func(tx pgx.Tx, principal authz.Principal, pub *agent.Publication) (httpkit.Reply, access.Event, error) {
		if pub.Retired {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "publication_retired", "Retired prompts cannot be shared.")
		}
		var targetName string
		if req.TargetProjectID != nil {
			if *req.TargetProjectID == pub.ProjectID {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("target_project_id", "Cannot share a prompt with its owning project.")
			}
			if err := tx.QueryRow(r.Context(), `SELECT name FROM olp.projects WHERE id=$1`, *req.TargetProjectID).Scan(&targetName); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return httpkit.Reply{}, access.Event{}, problem.Invalid("target_project_id", "Target project was not found.")
				}
				return httpkit.Reply{}, access.Event{}, err
			}
		} else if req.TargetOrganizationID != nil {
			if err := tx.QueryRow(r.Context(), `SELECT name FROM olp.organizations WHERE id=$1`, *req.TargetOrganizationID).Scan(&targetName); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return httpkit.Reply{}, access.Event{}, problem.Invalid("target_organization_id", "Target organization was not found.")
				}
				return httpkit.Reply{}, access.Event{}, err
			}
		}

		share := agent.PromptShare{
			ID:                   ids.New(),
			PublicationID:        pub.ID,
			TargetProjectID:      req.TargetProjectID,
			TargetOrganizationID: req.TargetOrganizationID,
			TargetName:           targetName,
			CreatedBy:            principal.UserID(),
		}
		err := tx.QueryRow(r.Context(), `INSERT INTO olp.prompt_shares(id,publication_id,target_project_id,target_organization_id,created_by) VALUES($1,$2,$3,$4,$5) RETURNING created_at`, share.ID, share.PublicationID, share.TargetProjectID, share.TargetOrganizationID, share.CreatedBy).Scan(&share.CreatedAt)
		if err != nil {
			if database.IsUniqueViolation(err) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "share_exists", "This prompt is already shared with the selected target.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Reply{
			Status:   http.StatusCreated,
			Body:     share,
			Location: "/api/v1/prompts/" + pub.ID + "/shares/" + share.ID,
		}
		return reply, access.Event{Action: "prompt.share.create", Resource: "prompt", ID: pub.ID, Project: &pub.ProjectID}, nil
	})
}

func (s *Server) deleteShare(r *http.Request) (httpkit.Reply, error) {
	pubID, err := httpkit.IDParam(r, "publication_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	shareID, err := httpkit.IDParam(r, "share_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.ProjectRow("agent_publications", pubID)
	return access.Mutate(s.access, r, plan, json.RawMessage(`{}`), func(tx pgx.Tx, principal authz.Principal) (*agent.Publication, error) {
		return requirePromptOwnerManager(r.Context(), tx, principal, pubID, true)
	}, func(tx pgx.Tx, _ authz.Principal, pub *agent.Publication) (httpkit.Reply, access.Event, error) {
		tag, err := tx.Exec(r.Context(), `DELETE FROM olp.prompt_shares WHERE id=$1 AND publication_id=$2`, shareID, pub.ID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if tag.RowsAffected() == 0 {
			return httpkit.Reply{}, access.Event{}, problem.NotFound
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "prompt.share.delete", Resource: "prompt", ID: pub.ID, Project: &pub.ProjectID}, nil
	})
}
