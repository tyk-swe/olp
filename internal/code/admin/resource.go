package admin

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type Resource struct{ table, audit string }

var (
	Accounts = Resource{table: "code_accounts", audit: "code_account"}
	Pools    = Resource{table: "code_pools", audit: "code_pool"}
	Routes   = Resource{table: "code_routes", audit: "code_route"}
	Budgets  = Resource{table: "code_token_budgets", audit: "code_budget"}
)

type Writer func(tx pgx.Tx, p authz.Principal, id, etag string, existing bool) (any, error)

func Write(s *access.Server, r *http.Request, resource Resource, project, unique string, input any, write Writer) (httpkit.Reply, error) {
	projectID, err := ids.Parse(project)
	if err != nil {
		return httpkit.Reply{}, err
	}
	projectPlan := access.Change("code_project", projectID)
	if r.PathValue("id") != "" {
		return access.Transact(s, r, access.ProjectRow(database.Resource(resource.table), r.PathValue("id")).And(projectPlan), target(s, r, resource, projectID), func(tx pgx.Tx, p authz.Principal, id string) (httpkit.Reply, access.Event, error) {
			etag := ids.New()
			body, err := write(tx, p, id, etag, true)
			return httpkit.Detail(body, etag), resource.written(id, projectID), err
		})
	}
	admitted := func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		return struct{}{}, s.RequireProject(r.Context(), tx, p, &projectID)
	}
	return access.Mutate(s, r, resource.creation(projectID, unique).And(projectPlan), input, admitted, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		id, etag := ids.New(), ids.New()
		body, err := write(tx, p, id, etag, false)
		return httpkit.Reply{Status: http.StatusCreated, Body: body, ETag: etag, Location: r.URL.Path + "/" + id}, resource.written(id, projectID), err
	})
}

func (resource Resource) creation(project, unique string) access.WritePlan {
	if resource == Routes {
		return access.Create("routes", nil, unique).InProject(&project).With(database.Publication(database.Shared))
	}
	return access.Named(database.Resource(resource.table), &project, unique)
}

func target(s *access.Server, r *http.Request, resource Resource, projectID string) func(pgx.Tx, authz.Principal) (string, error) {
	return func(tx pgx.Tx, p authz.Principal) (string, error) {
		if err := s.RequireProject(r.Context(), tx, p, &projectID); err != nil {
			return "", err
		}
		id, err := ids.Parse(r.PathValue("id"))
		if err != nil {
			return "", err
		}
		var oldProject, oldETag string
		if err := tx.QueryRow(r.Context(), `SELECT project_id::text,etag::text FROM olp.`+resource.table+` WHERE id=$1`, id).Scan(&oldProject, &oldETag); err != nil {
			return "", err
		}
		if err := p.Project(&oldProject, authz.Change); err != nil {
			return "", err
		}
		if oldProject != projectID {
			return "", problem.Invalid("project_id", "The project is immutable.")
		}
		return id, httpkit.Match(r, oldETag)
	}
}

func (resource Resource) written(id, projectID string) access.Event {
	return access.Event{Action: resource.audit + ".write", Resource: resource.audit, ID: id, Project: &projectID}
}

// Match matches a listing's rows to a query field by SQL other than its
// equality with the field of x: a condition on the field's value, written
// $%[1]d.
type Match struct {
	Field, SQL string
	Many       bool
}

const maxMatchedIDs = 100

func matchValue(field, value string, many bool) (any, error) {
	if !many {
		return ids.Parse(value)
	}
	parsed, err := ids.ParseAll(strings.Split(value, ","))
	if err != nil || len(parsed) > maxMatchedIDs {
		return nil, problem.Invalid(field, fmt.Sprintf("Use at most %d comma-separated UUIDs.", maxMatchedIDs))
	}
	return parsed, nil
}

func List[T any](s *access.Server, r *http.Request, p authz.Principal, id func(T) string, selectSQL string, matches ...Match) (httpkit.Reply, error) {
	return list(s, r, p, id, selectSQL, false, matches)
}

// UsageList adds digest filtering for the two content-free usage ledgers.
func UsageList[T any](s *access.Server, r *http.Request, p authz.Principal, id func(T) string, selectSQL string, matches ...Match) (httpkit.Reply, error) {
	return list(s, r, p, id, selectSQL, true, matches)
}

type listParam struct{ name, value string }

func list[T any](s *access.Server, r *http.Request, p authz.Principal, id func(T) string, selectSQL string, endUsers bool, matches []Match, parameters ...listParam) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	project, err := p.ProjectFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var where strings.Builder
	where.WriteString(` WHERE x.id<$1 AND ($2 OR x.project_id=ANY($3::uuid[])) AND ($4='' OR x.project_id::text=$4)`)
	args := []any{page.Before, p.AllProjects, p.ProjectIDs(), project, page.Limit + 1}
	query := selectSQL
	for _, param := range parameters {
		args = append(args, param.value)
		query = strings.ReplaceAll(query, param.name, fmt.Sprintf("$%d", len(args)))
	}
	if digest := r.URL.Query().Get("end_user_digest"); endUsers && digest != "" {
		if digest == "unidentified" {
			digest = ""
		} else if !attribution.ValidEndUserDigest(digest) {
			return httpkit.Reply{}, problem.Invalid("end_user_digest", "Use an end-user digest or unidentified.")
		}
		args = append(args, digest)
		fmt.Fprintf(&where, " AND x.end_user_digest=$%d", len(args))
	}
	fields := []string{"route_id", "api_key_id", "account_id", "binding_id"}
	extra := slices.Collect(func(yield func(string) bool) {
		for _, match := range matches {
			if !slices.Contains(fields, match.Field) && !yield(match.Field) {
				return
			}
		}
	})
	for _, field := range slices.Concat(fields, extra) {
		if value := r.URL.Query().Get(field); value != "" {
			i := slices.IndexFunc(matches, func(m Match) bool { return m.Field == field })
			matched, err := matchValue(field, value, i >= 0 && matches[i].Many)
			if err != nil {
				return httpkit.Reply{}, err
			}
			args = append(args, matched)
			condition := fmt.Sprintf("to_jsonb(x)->>'%s'=$%d", field, len(args))
			if i >= 0 {
				condition = fmt.Sprintf(matches[i].SQL, len(args))
			}
			where.WriteString(" AND ")
			where.WriteString(condition)
		}
	}
	items, err := database.QueryRows[T](r.Context(), s.Pool, query+where.String()+` ORDER BY x.id DESC LIMIT $5`, args...)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, id), nil
}

func scoped(ctx context.Context, tx pgx.Tx, table, id, project string) error {
	var matches bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.`+table+` WHERE id=$1 AND project_id=$2)`, id, project).Scan(&matches)
	if err != nil {
		return err
	}
	if !matches {
		return problem.NotFound
	}
	return nil
}
