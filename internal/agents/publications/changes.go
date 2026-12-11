package publications

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/release"
)

type draftRequest struct {
	agent.Draft
	Credential        json.RawMessage `json:"credential,omitempty"`
	EntraClientSecret *string         `json:"entra_client_secret,omitempty"`
}
type labelRequest struct {
	RevisionID string `json:"revision_id"`
}
type change struct {
	draft draftRequest
	label labelRequest
	input json.RawMessage
}

func decodeChange(r *http.Request, kind, action string) (change, error) {
	switch action {
	case "create", "update":
		var request draftRequest
		if err := httpkit.DecodeUnique(r, &request); err != nil {
			return change{}, err
		}
		if err := request.Draft.Validate(kind); err != nil {
			return change{}, problem.Invalid("draft", err.Error())
		}
		input, err := json.Marshal(request)
		return change{draft: request, input: input}, err
	case "label":
		var label labelRequest
		if err := httpwire.DecodeUnique(r, &label, 1024); err != nil {
			return change{}, err
		}
		input, err := json.Marshal(label)
		return change{label: label, input: input}, err
	default:
		return change{input: json.RawMessage(`{}`)}, nil
	}
}
func (s *Server) current(r *http.Request, tx pgx.Tx, p authz.Principal, kind, action string, input change) (*agent.Publication, error) {
	if action == "create" {
		return nil, s.access.RequireProject(r.Context(), tx, p, &input.draft.ProjectID)
	}
	id, err := httpkit.IDParam(r, "publication_id")
	if err != nil {
		return nil, err
	}
	current, loadErr := Load(r.Context(), tx, id, kind, true)
	if loadErr != nil {
		return nil, mapConflict(loadErr)
	}
	if err := p.Project(&current.ProjectID, authz.Change); err != nil {
		return nil, err
	}
	return current, nil
}
func (s *Server) apply(r *http.Request, tx pgx.Tx, p authz.Principal, current *agent.Publication, kind, action string, input change) (agent.Publication, error) {
	switch action {
	case "create", "update":
		credentialID, err := s.credential(r.Context(), tx, current, input.draft.Draft, input.draft.Credential, input.draft.EntraClientSecret)
		if err != nil {
			return agent.Publication{}, err
		}
		draft := WithCredential(input.draft.Draft, credentialID)
		if err := AuthorizeTrustChange(p, current, draft); err != nil {
			return agent.Publication{}, err
		}
		return SaveDraft(r.Context(), tx, p.UserID(), current, kind, draft, s.egress)
	case "publish":
		return Publish(r.Context(), tx, p.UserID(), *current)
	case "retire", "label":
		next := agent.Publication{ID: current.ID, Kind: current.Kind, ProjectID: current.ProjectID, Name: current.Name, ETag: ids.New(), Draft: current.Draft, RevisionID: current.RevisionID, Retired: action == "retire"}
		if action == "label" {
			if err := SetLabel(r.Context(), tx, next, r.PathValue("label"), input.label.RevisionID, next.ETag); err != nil {
				return agent.Publication{}, err
			}
		}
		_, err := tx.Exec(r.Context(), `UPDATE olp.agent_publications SET retired=$2,etag=$3 WHERE id=$1`, next.ID, next.Retired, next.ETag)
		return next, err
	default:
		return agent.Publication{}, problem.Invalid("action", "Unknown publication action.")
	}
}
func (s *Server) publishAgent(r *http.Request) (httpkit.Reply, error) {
	input := change{input: json.RawMessage(`{}`)}
	preflight, replay, err := access.Preflight(s.access, r, access.ProjectRow("agent_publications", r.PathValue("publication_id")), input.input, func(tx pgx.Tx, principal authz.Principal) (*agent.Publication, error) {
		current, err := s.current(r, tx, principal, "agent", "publish", input)
		if err != nil {
			return nil, err
		}
		if err := httpkit.Match(r, current.ETag); err != nil {
			return nil, err
		}
		if current.Retired {
			return nil, problem.Fail(409, "publication_retired", "Retired history cannot be changed.")
		}
		if err := ValidateReferences(r.Context(), tx, "agent", current.Draft); err != nil {
			return nil, err
		}
		return current, nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	if replay != nil {
		return *replay, nil
	}
	if preflight.Draft.Agent == nil || s.validateAgent == nil || s.validateAgent(r.Context(), *preflight.Draft.Agent) != nil {
		return httpkit.Reply{}, problem.Invalid("agent", "The pinned agent card must declare the configured protocol and JSON-RPC endpoint.")
	}
	return access.Mutate(s.access, r, access.ProjectRow("agent_publications", r.PathValue("publication_id")).Authority().Publish(), input.input, func(tx pgx.Tx, principal authz.Principal) (*agent.Publication, error) {
		return s.current(r, tx, principal, "agent", "publish", input)
	}, func(tx pgx.Tx, principal authz.Principal, current *agent.Publication) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if current.Retired {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "publication_retired", "Retired history cannot be changed.")
		}
		if current.ETag != preflight.ETag {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "publication_changed", "The publication changed while validating the agent card. Retry publish.")
		}
		next, applyErr := Publish(r.Context(), tx, principal.UserID(), *current)
		if applyErr != nil {
			return httpkit.Reply{}, access.Event{}, applyErr
		}
		if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if s.runtimePublisher != nil {
			if err := s.runtimePublisher(r.Context(), tx, principal.UserID()); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		return publicationReply(next, "publish"), access.Event{Action: "agent.publish", Resource: "agent", ID: next.ID, Project: &next.ProjectID}, nil
	})
}

func (s *Server) write(r *http.Request, kind, action string) (httpkit.Reply, error) {
	input, err := decodeChange(r, kind, action)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.access, r, publicationPlan(r, kind, action, input), input.input, func(tx pgx.Tx, principal authz.Principal) (*agent.Publication, error) {
		return s.current(r, tx, principal, kind, action, input)
	}, func(tx pgx.Tx, principal authz.Principal, current *agent.Publication) (httpkit.Reply, access.Event, error) {
		if current != nil {
			if err := httpkit.Match(r, current.ETag); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if current.Retired {
				return httpkit.Reply{}, access.Event{}, problem.Fail(409, "publication_retired", "Retired history cannot be changed.")
			}
		}
		next, applyErr := s.apply(r, tx, principal, current, kind, action, input)
		if applyErr != nil {
			if database.IsUniqueViolation(applyErr) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(409, "publication_exists", "Choose an unused name in this project.")
			}
			return httpkit.Reply{}, access.Event{}, applyErr
		}
		if action == "publish" || action == "retire" || action == "label" {
			if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if s.runtimePublisher != nil {
				if err := s.runtimePublisher(r.Context(), tx, principal.UserID()); err != nil {
					return httpkit.Reply{}, access.Event{}, err
				}
			}
		}
		return publicationReply(next, action), access.Event{Action: kind + "." + action, Resource: kind, ID: next.ID, Project: &next.ProjectID}, nil
	})
}
func publicationReply(publication agent.Publication, action string) httpkit.Reply {
	if action == "retire" {
		return httpkit.Reply{Status: http.StatusNoContent}
	}
	detail := httpkit.Detail(publication, publication.ETag)
	if action == "create" {
		return httpkit.Reply{Status: http.StatusCreated, Body: detail.Body, ETag: detail.ETag, Location: "/api/v1/" + publication.Kind + "s/" + publication.ID}
	}
	return detail
}

func publicationPlan(r *http.Request, kind, action string, input change) access.WritePlan {
	if action == "create" {
		return access.Named("agent_publications", &input.draft.ProjectID, kind+":"+input.draft.Name).And(access.Change("publication_limit", input.draft.ProjectID))
	}
	plan := access.ProjectRow("agent_publications", r.PathValue("publication_id"))
	if action == "update" {
		return plan
	}
	return plan.Authority().Publish()
}
