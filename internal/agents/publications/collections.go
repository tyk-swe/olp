package publications

import (
	"context"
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
	"github.com/tyk-swe/olp/internal/platform/database"
)

const (
	maxCollectionDepth       = 3
	maxCollectionsPerProject = 256
)

type collectionRequest struct {
	ProjectID   string  `json:"project_id,omitempty"`
	ParentID    *string `json:"parent_id,omitempty"`
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
}

func normalizeCollectionRequest(req collectionRequest, requireProject bool) (collectionRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Description = strings.TrimSpace(req.Description)
	if requireProject && !ids.Valid(req.ProjectID) {
		return collectionRequest{}, problem.Invalid("project_id", "Choose an owning project.")
	}
	if req.ProjectID != "" && !ids.Valid(req.ProjectID) {
		return collectionRequest{}, problem.Invalid("project_id", "Use a valid project UUID.")
	}
	if len(req.Name) == 0 || len(req.Name) > 100 || strings.ContainsAny(req.Name, "\x00\r\n") {
		return collectionRequest{}, problem.Invalid("name", "Use 1-100 characters.")
	}
	if len(req.Description) > 500 {
		return collectionRequest{}, problem.Invalid("description", "Use at most 500 characters.")
	}
	if req.ParentID != nil {
		trimmed := strings.TrimSpace(*req.ParentID)
		if trimmed == "" {
			req.ParentID = nil
		} else {
			if !ids.Valid(trimmed) {
				return collectionRequest{}, problem.Invalid("parent_id", "Use a valid parent collection UUID.")
			}
			req.ParentID = &trimmed
		}
	}
	return req, nil
}

// ValidateCollectionHierarchy validates that setting collectionID's parent to parentID
// does not introduce a cycle, references a collection in the same project map, and keeps
// total nesting depth within maxCollectionDepth (3 levels).
func ValidateCollectionHierarchy(parents map[string]*string, collectionID string, parentID *string) error {
	if parentID == nil || *parentID == "" {
		return nil
	}
	if collectionID != "" && *parentID == collectionID {
		return problem.Invalid("parent_id", "A collection cannot be its own parent.")
	}
	if _, ok := parents[*parentID]; !ok {
		return problem.Invalid("parent_id", "Parent collection must exist in the same project.")
	}

	// Walk up from parentID to count ancestor depth and detect cycles.
	parentDepth := 0
	visited := make(map[string]bool)
	cursor := *parentID
	for cursor != "" {
		if cursor == collectionID || visited[cursor] {
			return problem.Invalid("parent_id", "Collection parent cannot create a cycle.")
		}
		visited[cursor] = true
		parentDepth++
		next, ok := parents[cursor]
		if !ok || next == nil {
			break
		}
		cursor = *next
	}

	// Compute max subtree depth rooted at collectionID (1 if new or leaf).
	subtreeDepth := 1
	if collectionID != "" {
		children := make(map[string][]string)
		for id, pid := range parents {
			if pid != nil && *pid != "" {
				children[*pid] = append(children[*pid], id)
			}
		}
		var maxDepth func(id string, seen map[string]bool) int
		maxDepth = func(id string, seen map[string]bool) int {
			best := 1
			for _, child := range children[id] {
				if seen[child] {
					continue
				}
				seen[child] = true
				if d := 1 + maxDepth(child, seen); d > best {
					best = d
				}
			}
			return best
		}
		subtreeDepth = maxDepth(collectionID, map[string]bool{collectionID: true})
	}

	if parentDepth+subtreeDepth > maxCollectionDepth {
		return problem.Invalid("parent_id", "Prompt collections can be nested at most 3 levels deep.")
	}
	return nil
}

func loadProjectCollectionParents(ctx context.Context, q database.Queryer, projectID string) (map[string]*string, error) {
	rows, err := q.Query(ctx, `SELECT id::text,parent_id::text FROM olp.prompt_collections WHERE project_id=$1`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	parents := make(map[string]*string)
	for rows.Next() {
		var id string
		var parentID *string
		if err := rows.Scan(&id, &parentID); err != nil {
			return nil, err
		}
		parents[id] = parentID
	}
	return parents, rows.Err()
}

func LoadCollection(ctx context.Context, q database.Queryer, id string, lock bool) (*agent.PromptCollection, error) {
	query := `SELECT id::text,project_id::text,parent_id::text,name,description,etag::text,created_by::text,created_at,updated_at FROM olp.prompt_collections WHERE id=$1`
	if lock {
		query += " FOR UPDATE"
	}
	c := &agent.PromptCollection{}
	err := q.QueryRow(ctx, query, id).Scan(&c.ID, &c.ProjectID, &c.ParentID, &c.Name, &c.Description, &c.ETag, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func (s *Server) listCollections(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	projectFilter, err := p.ProjectFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.access.Pool.Query(r.Context(), `SELECT id::text,project_id::text,parent_id::text,name,description,etag::text,created_by::text,created_at,updated_at FROM olp.prompt_collections WHERE id<$1 AND ($2 OR project_id=ANY($3::uuid[])) AND ($4='' OR project_id=$4::uuid) ORDER BY id DESC LIMIT $5`, page.Before, p.AllProjects, p.ProjectIDs(), projectFilter, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items, collectErr := pgx.CollectRows(rows, func(row pgx.CollectableRow) (agent.PromptCollection, error) {
		var c agent.PromptCollection
		err := row.Scan(&c.ID, &c.ProjectID, &c.ParentID, &c.Name, &c.Description, &c.ETag, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt)
		return c, err
	})
	if collectErr != nil {
		return httpkit.Reply{}, collectErr
	}
	return httpkit.ListReplyBy(items, page, func(item agent.PromptCollection) string { return item.ID }), rows.Err()
}

func (s *Server) getCollection(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "collection_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	c, err := LoadCollection(r.Context(), s.access.Pool, id, false)
	if err != nil {
		return httpkit.Reply{}, mapConflict(err)
	}
	if err := p.Project(&c.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(c, c.ETag), nil
}

func (s *Server) createCollection(r *http.Request) (httpkit.Reply, error) {
	var req collectionRequest
	if err := httpkit.DecodeUnique(r, &req); err != nil {
		return httpkit.Reply{}, err
	}
	req, err := normalizeCollectionRequest(req, true)
	if err != nil {
		return httpkit.Reply{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.Named("prompt_collections", &req.ProjectID, req.Name).And(access.Change("prompt_collection_tree", req.ProjectID))
	return access.Mutate(s.access, r, plan, body, func(tx pgx.Tx, principal authz.Principal) (*agent.PromptCollection, error) {
		return nil, s.access.RequireProject(r.Context(), tx, principal, &req.ProjectID)
	}, func(tx pgx.Tx, principal authz.Principal, _ *agent.PromptCollection) (httpkit.Reply, access.Event, error) {
		parents, err := loadProjectCollectionParents(r.Context(), tx, req.ProjectID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if len(parents) >= maxCollectionsPerProject {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("name", "This project has reached its prompt collection limit.")
		}
		if err := ValidateCollectionHierarchy(parents, "", req.ParentID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		c := agent.PromptCollection{
			ID:          ids.New(),
			ProjectID:   req.ProjectID,
			ParentID:    req.ParentID,
			Name:        req.Name,
			Description: req.Description,
			ETag:        ids.New(),
			CreatedBy:   principal.UserID(),
		}
		err = tx.QueryRow(r.Context(), `INSERT INTO olp.prompt_collections(id,project_id,parent_id,name,description,etag,created_by) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING created_at,updated_at`, c.ID, c.ProjectID, c.ParentID, c.Name, c.Description, c.ETag, c.CreatedBy).Scan(&c.CreatedAt, &c.UpdatedAt)
		if err != nil {
			if database.IsUniqueViolation(err) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "collection_exists", "Choose an unused collection name in this folder.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		detail := httpkit.Detail(c, c.ETag)
		reply := httpkit.Reply{Status: http.StatusCreated, Body: detail.Body, ETag: detail.ETag, Location: "/api/v1/prompt-collections/" + c.ID}
		return reply, access.Event{Action: "prompt_collection.create", Resource: "prompt_collection", ID: c.ID, Project: &c.ProjectID}, nil
	})
}

func (s *Server) updateCollection(r *http.Request) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "collection_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var req collectionRequest
	if err := httpkit.DecodeUnique(r, &req); err != nil {
		return httpkit.Reply{}, err
	}
	req, err = normalizeCollectionRequest(req, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.ProjectRow("prompt_collections", id)
	return access.Mutate(s.access, r, plan, body, func(tx pgx.Tx, principal authz.Principal) (*agent.PromptCollection, error) {
		current, loadErr := LoadCollection(r.Context(), tx, id, true)
		if loadErr != nil {
			return nil, mapConflict(loadErr)
		}
		if err := principal.Project(&current.ProjectID, authz.Change); err != nil {
			return nil, err
		}
		return current, nil
	}, func(tx pgx.Tx, _ authz.Principal, current *agent.PromptCollection) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if req.ProjectID != "" && req.ProjectID != current.ProjectID {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "collection_immutable", "Collection project ownership cannot be changed.")
		}
		parents, err := loadProjectCollectionParents(r.Context(), tx, current.ProjectID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := ValidateCollectionHierarchy(parents, current.ID, req.ParentID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		next := *current
		next.ParentID = req.ParentID
		next.Name = req.Name
		next.Description = req.Description
		next.ETag = ids.New()
		err = tx.QueryRow(r.Context(), `UPDATE olp.prompt_collections SET parent_id=$2,name=$3,description=$4,etag=$5,updated_at=now() WHERE id=$1 RETURNING updated_at`, next.ID, next.ParentID, next.Name, next.Description, next.ETag).Scan(&next.UpdatedAt)
		if err != nil {
			if database.IsUniqueViolation(err) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "collection_exists", "Choose an unused collection name in this folder.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(next, next.ETag), access.Event{Action: "prompt_collection.update", Resource: "prompt_collection", ID: next.ID, Project: &next.ProjectID}, nil
	})
}

func (s *Server) deleteCollection(r *http.Request) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "collection_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.ProjectRow("prompt_collections", id)
	return access.Mutate(s.access, r, plan, json.RawMessage(`{}`), func(tx pgx.Tx, principal authz.Principal) (*agent.PromptCollection, error) {
		current, loadErr := LoadCollection(r.Context(), tx, id, true)
		if loadErr != nil {
			return nil, mapConflict(loadErr)
		}
		if err := principal.Project(&current.ProjectID, authz.Change); err != nil {
			return nil, err
		}
		return current, nil
	}, func(tx pgx.Tx, _ authz.Principal, current *agent.PromptCollection) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM olp.prompt_collections WHERE id=$1`, current.ID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "prompt_collection.delete", Resource: "prompt_collection", ID: current.ID, Project: &current.ProjectID}, nil
	})
}
