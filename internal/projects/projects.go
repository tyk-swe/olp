package projects

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
)

const projectFields = `'organization_id',p.organization_id,'id',p.id,'name',p.name,'etag',p.etag,'created_by',p.created_by,'created_by_email',u.email,'created_at',p.created_at,'updated_at',p.updated_at,'member_count',(SELECT count(*) FROM olp.project_members m WHERE m.project_id=p.id)`

const projectFrom = " FROM olp.projects p JOIN olp.users u ON u.id=p.created_by"

type projectListItem struct {
	CreatedAt      string  `json:"created_at"`
	CreatedBy      string  `json:"created_by"`
	CreatedByEmail string  `json:"created_by_email"`
	ETag           string  `json:"etag"`
	ID             string  `json:"id"`
	MemberCount    int64   `json:"member_count"`
	Name           string  `json:"name"`
	OrganizationID *string `json:"organization_id"`
	UpdatedAt      string  `json:"updated_at"`
}

func (s *Server) projects(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	if err := organizationProject(r, s.access.Pool, principal, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	p, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[projectListItem](r.Context(), s.access.Pool, `SELECT to_json(p.created_at)#>>'{}',p.created_by::text,u.email,
	p.etag::text,p.id::text,(SELECT count(*) FROM olp.project_members m WHERE m.project_id=p.id),
	p.name,p.organization_id::text,to_json(p.updated_at)#>>'{}'`+projectFrom+" WHERE p.id<$1 AND ($3::uuid IS NULL OR p.organization_id=$3) ORDER BY p.id DESC LIMIT $2", p.Before, p.Limit+1, nullableOrganizationPath(r))
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, p, func(item projectListItem) string { return item.ID }), nil
}

func (s *Server) project(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = organizationProject(r, s.access.Pool, principal, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var data []byte
	var etag string
	err = s.access.Pool.QueryRow(r.Context(), "SELECT jsonb_build_object("+projectFields+"),p.etag::text"+projectFrom+" WHERE p.id=$1", id).Scan(&data, &etag)
	return httpkit.Detail(json.RawMessage(data), etag), err
}

func duplicateName(err error) bool {
	return database.IsUniqueViolation(err, "projects_name")
}

func (s *Server) createProject(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input struct {
		Name string `json:"name"`
	}
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.access, r, projectCreation(r, input.Name), input, func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		return struct{}{}, organizationProject(r, tx, p, authz.Change)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		input.Name = strings.TrimSpace(input.Name)
		if err := problem.ValidateText("name", input.Name, 100); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		organization := nullableOrganizationPath(r)
		id, etag, err := CreateProjectInOrganization(r.Context(), tx, input.Name, p.UserID(), organization)
		if err == nil && organization != nil {
			_, err = release.AdvanceAuthority(r.Context(), tx)
		}
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var data []byte
		if err = tx.QueryRow(r.Context(), "SELECT jsonb_build_object("+projectFields+")"+projectFrom+" WHERE p.id=$1", id).Scan(&data); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: 201, Location: "/api/v1/projects/" + id, ETag: etag, Body: json.RawMessage(data)}
		return result, access.Event{Action: "project.create", Resource: "project", ID: id}, nil
	})
}

func loadProject(r *http.Request, tx pgx.Tx, id string) (string, error) {
	var etag string
	err := tx.QueryRow(r.Context(), "SELECT etag::text FROM olp.projects WHERE id=$1 FOR UPDATE", id).Scan(&etag)
	return etag, err
}

func (s *Server) updateProject(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input struct {
		Name string `json:"name"`
	}
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	name := strings.TrimSpace(input.Name)
	if err := problem.ValidateText("name", name, 100); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.access, r, access.Row("projects", id).And(access.Named("projects", nil, name)), func(tx pgx.Tx, p authz.Principal) (string, error) {
		if err := organizationProject(r, tx, p, authz.Change); err != nil {
			return "", err
		}
		return loadProject(r, tx, id)
	}, func(tx pgx.Tx, _ authz.Principal, etag string) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		nextETag := ids.New()
		if _, err := tx.Exec(r.Context(), "UPDATE olp.projects SET name=$2,etag=$3,updated_at=now() WHERE id=$1", id, name, nextETag); duplicateName(err) {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "project_name_taken", "A project with this name already exists.")
		} else if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var data []byte
		if err := tx.QueryRow(r.Context(), "SELECT jsonb_build_object("+projectFields+")"+projectFrom+" WHERE p.id=$1", id).Scan(&data); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(json.RawMessage(data), nextETag), access.Event{Action: "project.update", Resource: "project", ID: id}, nil
	})
}

const projectMemberFields = `'user_id',m.user_id,'project_role',m.role,'email',u.email,'display_name',u.display_name,'role',u.role,'active',u.active,'added_by',m.added_by,'added_by_email',a.email,'created_at',m.created_at`

const projectMemberFrom = " FROM olp.project_members m JOIN olp.users u ON u.id=m.user_id JOIN olp.users a ON a.id=m.added_by"

type projectMemberListItem struct {
	Active       bool   `json:"active"`
	AddedBy      string `json:"added_by"`
	AddedByEmail string `json:"added_by_email"`
	CreatedAt    string `json:"created_at"`
	DisplayName  string `json:"display_name"`
	Email        string `json:"email"`
	ProjectRole  string `json:"project_role"`
	Role         string `json:"role"`
	UserID       string `json:"user_id"`
}

func (s *Server) projectMembers(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = organizationProject(r, s.access.Pool, principal, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var exists bool
	if err = s.access.Pool.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM olp.projects WHERE id=$1)", id).Scan(&exists); err != nil {
		return httpkit.Reply{}, err
	}
	if !exists {
		return httpkit.Reply{}, pgx.ErrNoRows
	}
	p, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[projectMemberListItem](r.Context(), s.access.Pool, `SELECT u.active,m.added_by::text,a.email,
	to_json(m.created_at)#>>'{}',u.display_name,u.email,
	m.role,u.role,m.user_id::text`+projectMemberFrom+" WHERE m.project_id=$1 AND m.user_id<$2 ORDER BY m.user_id DESC LIMIT $3", id, p.Before, p.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, p, func(item projectMemberListItem) string { return item.UserID }), nil
}

func (s *Server) projectMemberships(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	// The principal already carries its project roles, whether a member's
	// own or those a management token inherits from its creator.
	rows, err := s.access.Pool.Query(r.Context(), "SELECT id::text,name,organization_id::text FROM olp.projects WHERE $1 OR id=ANY($2::uuid[]) ORDER BY lower(name),id", p.AllProjects, p.ProjectIDs())
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, name string
		var orgID *string
		if err = rows.Scan(&id, &name, &orgID); err != nil {
			return httpkit.Reply{}, err
		}
		role := "manager"
		if !p.AllProjects {
			role = p.Projects[id]
		}
		items = append(items, map[string]any{"id": id, "name": name, "role": role, "organization_id": orgID})
	}
	return httpkit.OK(map[string]any{"items": items}), rows.Err()
}

func (s *Server) putProjectMember(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return s.writeProjectMember(r, false)
}

func (s *Server) deleteProjectMember(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return s.writeProjectMember(r, true)
}

func (s *Server) writeProjectMember(r *http.Request, remove bool) (httpkit.Reply, error) {
	var input struct {
		Role string `json:"role"`
	}
	if !remove {
		if err := httpkit.Decode(r, &input); err != nil {
			return httpkit.Reply{}, err
		}
		if input.Role != "manager" && input.Role != "viewer" {
			return httpkit.Reply{}, problem.Invalid("role", "Use manager or viewer.")
		}
	}
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	userID, err := httpkit.IDParam(r, "user_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.access, r, access.Row("projects", projectID).Permissions(userID).With(database.Membership("projects", projectID, database.Exclusive)).Authority(), func(tx pgx.Tx, p authz.Principal) (string, error) {
		if err := organizationProject(r, tx, p, authz.Change); err != nil {
			return "", err
		}
		return loadProject(r, tx, projectID)
	}, func(tx pgx.Tx, p authz.Principal, _ string) (httpkit.Reply, access.Event, error) {
		var exists bool
		if err := tx.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM olp.users WHERE id=$1)", userID).Scan(&exists); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if !exists {
			return httpkit.Reply{}, access.Event{}, pgx.ErrNoRows
		}
		var previousRole *string
		if err := tx.QueryRow(r.Context(), "SELECT role FROM olp.project_members WHERE project_id=$1 AND user_id=$2", projectID, userID).Scan(&previousRole); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return httpkit.Reply{}, access.Event{}, err
		}
		if remove {
			tag, err := tx.Exec(r.Context(), "DELETE FROM olp.project_members WHERE project_id=$1 AND user_id=$2", projectID, userID)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if tag.RowsAffected() == 0 {
				return httpkit.Reply{}, access.Event{}, pgx.ErrNoRows
			}
		} else {
			if _, err := tx.Exec(r.Context(), "INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,$3,$4) ON CONFLICT(project_id,user_id) DO UPDATE SET role=excluded.role", projectID, userID, input.Role, p.UserID()); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		var hasManager bool
		if err := tx.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM olp.effective_project_members WHERE project_id=$1 AND role='manager')", projectID).Scan(&hasManager); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if !hasManager && p.Authorize(authz.ManageProjects) != nil {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "last_project_manager", "Keep at least one project manager.")
		}
		if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := s.ownerCheck(r.Context(), tx, s.access.LocalLoginDisabled()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		nextETag := ids.New()
		if _, err := tx.Exec(r.Context(), "UPDATE olp.projects SET etag=$2,updated_at=now() WHERE id=$1", projectID, nextETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var before any
		if previousRole != nil {
			before = map[string]any{"user_id": userID, "role": *previousRole}
		}
		if remove {
			return httpkit.Reply{Status: 204}, access.Event{
				Action:   "project.member.remove",
				Resource: "project",
				ID:       projectID,
				Before:   before,
			}, nil
		}
		var data []byte
		if err := tx.QueryRow(r.Context(), "SELECT jsonb_build_object("+projectMemberFields+")"+projectMemberFrom+" WHERE m.project_id=$1 AND m.user_id=$2", projectID, userID).Scan(&data); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(json.RawMessage(data), nextETag), access.Event{
			Action:   "project.member.assign",
			Resource: "project",
			ID:       projectID,
			Before:   before,
			After:    map[string]any{"user_id": userID, "role": input.Role},
		}, nil
	})
}

func projectCreation(r *http.Request, name string) access.WritePlan {
	plan := access.Named("projects", nil, name)
	if org := nullableOrganizationPath(r); org != nil {
		return plan.With(database.Membership("organizations", *org, database.Shared)).Authority()
	}
	return plan
}
