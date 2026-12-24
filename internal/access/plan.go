package access

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type WritePlan struct {
	scopes []database.Scope
	rows   []row
}

type row struct {
	table        database.Resource
	id           string
	projectOwned bool
}

func Installation() WritePlan {
	return WritePlan{scopes: []database.Scope{database.InstallationScope(database.Exclusive)}}
}

func Change(kind database.Resource, id string) WritePlan {
	return WritePlan{scopes: []database.Scope{database.Root(kind, id, database.Exclusive)}}
}

func Row(table database.Resource, id string) WritePlan {
	return rowPlan(table, id, false)
}

func ProjectRow(table database.Resource, id string) WritePlan {
	return rowPlan(table, id, true)
}

func rowPlan(table database.Resource, raw string, projectOwned bool) WritePlan {
	id := canonicalID(raw)
	return WritePlan{
		scopes: []database.Scope{database.Root(table, id, database.Exclusive)},
		rows:   []row{{table: table, id: id, projectOwned: projectOwned}},
	}
}

func canonicalID(raw string) string {
	if id, err := ids.Parse(raw); err == nil {
		return id
	}
	return raw
}

func Create(kind database.Resource, project *string, key string) WritePlan {
	return WritePlan{scopes: []database.Scope{database.Creation(kind, canonicalID(ptr.Value(project)), key)}}.InProject(project)
}

func Named(kind database.Resource, project *string, name string) WritePlan {
	return Create(kind, project, strings.ToLower(strings.TrimSpace(name)))
}

func (p WritePlan) And(other WritePlan) WritePlan {
	return WritePlan{scopes: slices.Concat(p.scopes, other.scopes), rows: slices.Concat(p.rows, other.rows)}
}

func (p WritePlan) With(scopes ...database.Scope) WritePlan {
	return WritePlan{scopes: slices.Concat(p.scopes, scopes), rows: p.rows}
}

func (p WritePlan) InProject(project *string) WritePlan {
	return p.With(projectScopes(project)...)
}

func projectScopes(project *string) []database.Scope {
	if project == nil {
		return nil
	}
	id := canonicalID(*project)
	return []database.Scope{database.Membership("projects", id, database.Shared), database.Root("projects", id, database.Shared)}
}

func (p WritePlan) Authority() WritePlan { return p.With(database.Authority(database.Exclusive)) }
func (p WritePlan) Publish() WritePlan   { return p.With(database.Publication(database.Exclusive)) }
func (p WritePlan) Directory() WritePlan { return p.With(database.Directory(database.Exclusive)) }
func (p WritePlan) Permissions(id string) WritePlan {
	if id == "" {
		return p
	}
	return p.With(database.Principal(canonicalID(id), database.Exclusive))
}
func (p WritePlan) ManagedBy(source string) WritePlan {
	return p.With(database.Membership("role_management", source, database.Exclusive))
}
func (p WritePlan) Owners() WritePlan { return p.And(Change("owners", "")) }

func User(id string) WritePlan { return Row("users", id).Permissions(id) }

func Self(r *http.Request) WritePlan {
	caller, _ := r.Context().Value(requirementKey{}).(admission)
	return User(caller.user)
}

func (p WritePlan) forCaller(c admission, key string) WritePlan {
	if c.actor == "" {
		return p.With(database.Directory(database.Shared))
	}
	plan := p.With(database.Directory(database.Shared), database.Principal(c.actor, database.Shared), database.Principal(c.user, database.Shared), database.Membership("role_management", c.source, database.Shared))
	if key != "" {
		return plan.With(database.Replay(c.actor, key))
	}
	return plan
}

type owner struct {
	target  row
	project *string
}

func (p WritePlan) resolve(ctx context.Context, q database.Queryer) ([]owner, error) {
	rows := slices.Clone(p.rows)
	slices.SortFunc(rows, func(a, b row) int {
		return cmp.Or(cmp.Compare(a.table, b.table), cmp.Compare(a.id, b.id), cmp.Compare(strength(b), strength(a)))
	})
	unique := slices.CompactFunc(rows, func(a, b row) bool { return a.table == b.table && a.id == b.id })
	owners := make([]owner, len(unique))
	for i, target := range unique {
		if !ids.ValidOrNil(target.id) {
			return nil, problem.Invalid("id", "Use a valid UUID.")
		}
		owners[i] = owner{target: target}
	}
	for i := 0; i < len(owners); {
		table := owners[i].target.table
		j := i + 1
		for j < len(owners) && owners[j].target.table == table {
			j++
		}
		var projectIDs []string
		for k := i; k < j; k++ {
			if owners[k].target.projectOwned {
				projectIDs = append(projectIDs, owners[k].target.id)
			}
		}
		if len(projectIDs) > 0 {
			found, err := loadTableProjects(ctx, q, table, projectIDs, true, false)
			if err != nil {
				return nil, err
			}
			for k := i; k < j; k++ {
				if owners[k].target.projectOwned {
					owners[k].project = found[owners[k].target.id]
				}
			}
		}
		i = j
	}
	return owners, nil
}

func strength(target row) int {
	if target.projectOwned {
		return 1
	}
	return 0
}

func loadTableProjects(ctx context.Context, q database.Queryer, table database.Resource, rowIDs []string, projectOwned, lock bool) (map[string]*string, error) {
	column := "NULL::text"
	if projectOwned {
		column = "project_id::text"
	}
	query := "SELECT id::text," + column + " FROM " + pgx.Identifier{"olp", string(table)}.Sanitize() + " WHERE id = ANY($1::uuid[])"
	if lock {
		query += " ORDER BY id FOR UPDATE"
	}
	rows, err := q.Query(ctx, query, rowIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[string]*string, len(rowIDs))
	for rows.Next() {
		var id string
		var project *string
		if err := rows.Scan(&id, &project); err != nil {
			return nil, err
		}
		found[id] = project
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

func (p WritePlan) acquire(ctx context.Context, tx pgx.Tx, owners []owner) error {
	projects := slices.Collect(func(yield func(database.Scope) bool) {
		for _, root := range owners {
			for _, scope := range projectScopes(root.project) {
				if !yield(scope) {
					return
				}
			}
		}
	})
	if err := database.Acquire(ctx, tx, slices.Concat(p.scopes, projects)...); err != nil {
		return err
	}
	for i := 0; i < len(owners); {
		table := owners[i].target.table
		j := i + 1
		for j < len(owners) && owners[j].target.table == table {
			j++
		}
		rowIDs := make([]string, j-i)
		hasProjectOwned := false
		for k := i; k < j; k++ {
			rowIDs[k-i] = owners[k].target.id
			if owners[k].target.projectOwned {
				hasProjectOwned = true
			}
		}
		start := time.Now()
		found, err := loadTableProjects(ctx, tx, table, rowIDs, hasProjectOwned, true)
		if err != nil {
			database.ObserveRowWait(start, err)
			return err
		}
		if len(found) > 0 {
			database.ObserveRowWait(start, nil)
		}
		for k := i; k < j; k++ {
			current, exists := found[owners[k].target.id]
			if !exists {
				continue
			}
			if owners[k].target.projectOwned && ptr.Value(current) != ptr.Value(owners[k].project) {
				return writeBusy()
			}
		}
		i = j
	}
	return nil
}
