package publications

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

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

type optionalCollectionID struct {
	Present bool
	Value   *string
}

func (o *optionalCollectionID) UnmarshalJSON(data []byte) error {
	o.Present = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "null" {
		o.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	s = strings.TrimSpace(s)
	if s == "" {
		o.Value = nil
		return nil
	}
	o.Value = &s
	return nil
}

func (o optionalCollectionID) MarshalJSON() ([]byte, error) {
	if !o.Present || o.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*o.Value)
}

type draftRequest struct {
	agent.Draft
	Credential        json.RawMessage      `json:"credential,omitempty"`
	EntraClientSecret *string              `json:"entra_client_secret,omitempty"`
	CollectionID      optionalCollectionID `json:"collection_id"`
}
type labelRequest struct {
	RevisionID                 string                    `json:"revision_id,omitempty"`
	Targets                    []agent.PromptLabelTarget `json:"targets,omitempty"`
	AllowIncompatibleVariables bool                      `json:"allow_incompatible_variables,omitempty"`
}

func (l labelRequest) resolvedTargets() ([]agent.PromptLabelTarget, error) {
	if len(l.Targets) > 0 && l.RevisionID != "" {
		return nil, problem.Invalid("targets", "Specify either revision_id or targets, not both.")
	}
	if len(l.Targets) > 0 {
		return l.Targets, nil
	}
	if l.RevisionID == "" {
		return nil, problem.Invalid("revision_id", "Specify a revision_id or weighted targets.")
	}
	return []agent.PromptLabelTarget{{RevisionID: l.RevisionID, Weight: 100}}, nil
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
		if request.CollectionID.Present {
			if kind != "prompt" && request.CollectionID.Value != nil {
				return change{}, problem.Invalid("collection_id", "Only prompt publications can belong to a collection.")
			}
			if request.CollectionID.Value != nil && !ids.Valid(*request.CollectionID.Value) {
				return change{}, problem.Invalid("collection_id", "Use a valid collection UUID.")
			}
		}
		input, err := json.Marshal(request)
		return change{draft: request, input: input}, err
	case "label":
		var label labelRequest
		if err := httpwire.DecodeUnique(r, &label, 8192); err != nil {
			return change{}, err
		}
		if _, err := label.resolvedTargets(); err != nil {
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
		if kind == "prompt" && errors.Is(err, problem.NotFound) && !current.Retired {
			shared, shareErr := HasPromptShare(r.Context(), tx, current.ID, p)
			if shareErr != nil {
				return nil, shareErr
			}
			if shared {
				return nil, problem.Forbidden()
			}
		}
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
		saved, err := SaveDraft(r.Context(), tx, p.UserID(), current, kind, draft, s.egress)
		if err != nil {
			return agent.Publication{}, err
		}
		if kind == "prompt" && input.draft.CollectionID.Present {
			if err := SetPromptCollection(r.Context(), tx, &saved, input.draft.CollectionID.Value); err != nil {
				return agent.Publication{}, err
			}
		}
		return saved, nil
	case "publish":
		return Publish(r.Context(), tx, p.UserID(), *current)
	case "retire", "label":
		next := agent.Publication{
			ID:                  current.ID,
			Kind:                current.Kind,
			ProjectID:           current.ProjectID,
			Name:                current.Name,
			ETag:                ids.New(),
			Draft:               current.Draft,
			RevisionID:          current.RevisionID,
			Retired:             action == "retire",
			CollectionID:        current.CollectionID,
			SourcePublicationID: current.SourcePublicationID,
			SourceRevisionID:    current.SourceRevisionID,
		}
		if action == "label" {
			targets, err := input.label.resolvedTargets()
			if err != nil {
				return agent.Publication{}, err
			}
			if err := SetLabelTargets(r.Context(), tx, next, r.PathValue("label"), targets, input.label.AllowIncompatibleVariables, next.ETag); err != nil {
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
	plan := access.ProjectRow("agent_publications", r.PathValue("publication_id"))
	load := func(tx pgx.Tx, p authz.Principal) (*agent.Publication, error) {
		return s.current(r, tx, p, "agent", "publish", input)
	}
	preflight, replay, err := access.Preflight(s.access, r, plan, input.input, load)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if replay != nil {
		return *replay, nil
	}
	if err := httpkit.Match(r, preflight.ETag); err != nil {
		return httpkit.Reply{}, err
	}
	if preflight.Retired {
		return httpkit.Reply{}, problem.Fail(409, "publication_retired", "Retired history cannot be changed.")
	}
	if err := ValidateReferences(r.Context(), s.access.Pool, "agent", preflight.Draft); err != nil {
		return httpkit.Reply{}, err
	}
	if preflight.Draft.Agent == nil {
		return httpkit.Reply{}, problem.Invalid("agent", "Supply an agent definition.")
	}
	if s.validateAgent != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.validateAgent(ctx, *preflight.Draft.Agent); err != nil {
			slog.WarnContext(r.Context(), "Agent card validation failed", "publication_id", preflight.ID)
		}
	}
	return access.Mutate(s.access, r, plan.Authority().Publish(), input.input, load, func(tx pgx.Tx, principal authz.Principal, current *agent.Publication) (httpkit.Reply, access.Event, error) {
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
		if kind == "prompt" && action != "retire" {
			labels, err := LoadPromptLabels(r.Context(), tx, next.ID)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			next.Labels = labels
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
