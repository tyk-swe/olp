package publications

import (
	"context"
	"errors"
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
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type Server struct {
	access           *access.Server
	egress           *egress.Policy
	validateAgent    func(context.Context, agent.Definition) error
	secrets          secrets.SecretStore
	runtimePublisher func(context.Context, pgx.Tx, string) error
}

func (s *Server) Register(mux *http.ServeMux) {
	for _, kind := range []string{"toolset", "agent", "prompt"} {
		root := "/api/v1/" + kind + "s"
		s.access.Route(mux, "GET "+root, func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.list(r, p, kind) })
		s.access.Route(mux, "POST "+root, func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.write(r, kind, "create") }, access.MaxBody(1<<20))
		s.access.Route(mux, "GET "+root+"/{publication_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.get(r, p, kind) })
		s.access.Route(mux, "PUT "+root+"/{publication_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.write(r, kind, "update") }, access.MaxBody(1<<20))
		s.access.Route(mux, "DELETE "+root+"/{publication_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.write(r, kind, "retire") })
		if kind == "agent" {
			s.access.Route(mux, "POST "+root+"/{publication_id}/publish", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.publishAgent(r) }, access.Deadline(35*time.Second))
		} else {
			s.access.Route(mux, "POST "+root+"/{publication_id}/publish", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.write(r, kind, "publish") })
		}
		s.access.Route(mux, "GET "+root+"/{publication_id}/revisions", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.listRevisions(r, p, kind) })
		s.access.Route(mux, "GET "+root+"/{publication_id}/revisions/{revision_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.revision(r, p, kind) })
	}
	s.access.Route(mux, "GET /api/v1/prompts/{publication_id}/metrics", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.metrics(r, p) })
	s.access.Route(mux, "PUT /api/v1/prompts/{publication_id}/labels/{label}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.write(r, "prompt", "label") })
	s.access.Route(mux, "POST /api/v1/prompts/{publication_id}/render", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.render(r, p) }, access.MaxBody(1<<20))
	s.access.Route(mux, "GET /api/v1/prompts/{publication_id}/shares", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.listShares(r, p) })
	s.access.Route(mux, "POST /api/v1/prompts/{publication_id}/shares", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.createShare(r) })
	s.access.Route(mux, "DELETE /api/v1/prompts/{publication_id}/shares/{share_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.deleteShare(r) })
	s.access.Route(mux, "POST /api/v1/prompts/{publication_id}/fork", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.forkPrompt(r) })
	s.access.Route(mux, "GET /api/v1/prompt-collections", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.listCollections(r, p) })
	s.access.Route(mux, "POST /api/v1/prompt-collections", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.createCollection(r) })
	s.access.Route(mux, "GET /api/v1/prompt-collections/{collection_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.getCollection(r, p) })
	s.access.Route(mux, "PUT /api/v1/prompt-collections/{collection_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.updateCollection(r) })
	s.access.Route(mux, "DELETE /api/v1/prompt-collections/{collection_id}", func(r *http.Request, p authz.Principal) (httpkit.Reply, error) { return s.deleteCollection(r) })
}

func (s *Server) list(r *http.Request, p authz.Principal, kind string) (httpkit.Reply, error) {
	if kind == "prompt" {
		return s.listPrompts(r, p)
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.access.Pool.Query(r.Context(), `SELECT id::text,kind,project_id::text,name,etag::text,latest_revision_id::text,retired FROM olp.agent_publications WHERE kind=$1 AND NOT retired AND id<$2 AND ($3 OR project_id=ANY($4::uuid[])) ORDER BY id DESC LIMIT $5`, kind, page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items, collectErr := pgx.CollectRows(rows, func(row pgx.CollectableRow) (publicationSummary, error) {
		var item publicationSummary
		err := row.Scan(&item.ID, &item.Kind, &item.ProjectID, &item.Name, &item.ETag, &item.RevisionID, &item.Retired)
		return item, err
	})
	if collectErr != nil {
		return httpkit.Reply{}, collectErr
	}

	return httpkit.ListReplyBy(items, page, func(item publicationSummary) string { return item.ID }), rows.Err()
}

func (s *Server) listPrompts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	q := r.URL.Query()
	collectionID := strings.TrimSpace(q.Get("collection_id"))
	if collectionID != "" && !ids.Valid(collectionID) {
		return httpkit.Reply{}, problem.Invalid("collection_id", "Use a valid collection UUID.")
	}
	scope := strings.TrimSpace(q.Get("scope"))
	switch scope {
	case "", "all", "owned", "shared":
	default:
		return httpkit.Reply{}, problem.Invalid("scope", "Use all, owned, or shared.")
	}

	projectIDs := p.ProjectIDs()
	orgIDs := p.OrganizationIDs()

	var whereScope string
	switch scope {
	case "owned":
		whereScope = `($2 OR p.project_id=ANY($3::uuid[]))`
	case "shared":
		if p.AllProjects {
			whereScope = `EXISTS(SELECT 1 FROM olp.prompt_shares s WHERE s.publication_id=p.id)`
		} else {
			whereScope = `(NOT (p.project_id=ANY($3::uuid[])) AND EXISTS(SELECT 1 FROM olp.prompt_shares s WHERE s.publication_id=p.id AND (s.target_project_id=ANY($3::uuid[]) OR s.target_organization_id=ANY($4::uuid[]))))`
		}
	default:
		whereScope = `($2 OR p.project_id=ANY($3::uuid[]) OR EXISTS(SELECT 1 FROM olp.prompt_shares s WHERE s.publication_id=p.id AND (s.target_project_id=ANY($3::uuid[]) OR s.target_organization_id=ANY($4::uuid[]))))`
	}

	query := `SELECT p.id::text,p.kind,p.project_id::text,p.name,p.etag::text,p.latest_revision_id::text,p.retired,p.collection_id::text,p.source_publication_id::text,p.source_revision_id::text FROM olp.agent_publications p WHERE p.kind='prompt' AND NOT p.retired AND p.id<$1 AND ` + whereScope + ` AND ($5='' OR p.collection_id=$5::uuid) ORDER BY p.id DESC LIMIT $6`
	rows, err := s.access.Pool.Query(r.Context(), query, page.Before, p.AllProjects, projectIDs, orgIDs, collectionID, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items, collectErr := pgx.CollectRows(rows, func(row pgx.CollectableRow) (publicationSummary, error) {
		var item publicationSummary
		err := row.Scan(&item.ID, &item.Kind, &item.ProjectID, &item.Name, &item.ETag, &item.RevisionID, &item.Retired, &item.CollectionID, &item.SourcePublicationID, &item.SourceRevisionID)
		if err == nil && !p.AllProjects {
			if _, owned := p.Projects[item.ProjectID]; !owned {
				item.Shared = true
			}
		}
		return item, err
	})
	if collectErr != nil {
		return httpkit.Reply{}, collectErr
	}
	return httpkit.ListReplyBy(items, page, func(item publicationSummary) string { return item.ID }), rows.Err()
}

func (s *Server) visible(r *http.Request, p authz.Principal, kind string) (*agent.Publication, error) {
	return visibleWith(r, s.access.Pool, p, kind)
}

func visibleWith(r *http.Request, q database.Queryer, p authz.Principal, kind string) (*agent.Publication, error) {
	id, err := httpkit.IDParam(r, "publication_id")
	if err != nil {
		return nil, err
	}
	d, err := Load(r.Context(), q, id, kind, false)
	if err != nil {
		return nil, mapConflict(err)
	}
	if err = p.Project(&d.ProjectID, authz.View); err != nil {
		if kind == "prompt" && errors.Is(err, problem.NotFound) && !d.Retired {
			shared, shareErr := HasPromptShare(r.Context(), q, d.ID, p)
			if shareErr != nil {
				return nil, shareErr
			}
			if shared {
				d.Shared = true
				return d, nil
			}
		}
		return nil, err
	}
	return d, nil
}
func (s *Server) get(r *http.Request, p authz.Principal, kind string) (httpkit.Reply, error) {
	d, err := s.visible(r, p, kind)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if kind == "prompt" {
		d.Labels, err = LoadPromptLabels(r.Context(), s.access.Pool, d.ID)
		if err != nil {
			return httpkit.Reply{}, err
		}
	}
	return httpkit.Detail(d, d.ETag), nil
}
func (s *Server) listRevisions(r *http.Request, p authz.Principal, kind string) (httpkit.Reply, error) {
	return listRevisionsWith(r, s.access.Pool, p, kind)
}

func listRevisionsWith(r *http.Request, q database.Queryer, p authz.Principal, kind string) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := visibleWith(r, q, p, kind)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := ListRevisions(r.Context(), q, d.ID, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item RevisionSummary) string { return item.ID }), nil
}

func (s *Server) revision(r *http.Request, p authz.Principal, kind string) (httpkit.Reply, error) {
	d, err := s.visible(r, p, kind)
	if err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "revision_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	v, err := LoadRevision(r.Context(), s.access.Pool, d.ID, id)
	if err != nil {
		return httpkit.Reply{}, mapConflict(err)
	}
	return httpkit.Detail(v, d.ETag), nil
}

type publicationSummary struct {
	ID                  string  `json:"id"`
	Kind                string  `json:"kind"`
	ProjectID           string  `json:"project_id"`
	Name                string  `json:"name"`
	ETag                string  `json:"etag"`
	RevisionID          *string `json:"revision_id"`
	Retired             bool    `json:"retired"`
	CollectionID        *string `json:"collection_id,omitempty"`
	SourcePublicationID *string `json:"source_publication_id,omitempty"`
	SourceRevisionID    *string `json:"source_revision_id,omitempty"`
	Shared              bool    `json:"shared,omitempty"`
}

func New(a *access.Server, policy *egress.Policy, validate func(context.Context, agent.Definition) error, store secrets.SecretStore, publish func(context.Context, pgx.Tx, string) error) *Server {
	return &Server{access: a, egress: policy, validateAgent: validate, secrets: store, runtimePublisher: publish}
}
