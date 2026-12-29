package projects

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
)

// ValidateTemplateReferences prevents removing templates still used by live local
// keys/groups, enabled workload mappings or the project policy, including during
// configuration promotion. Workload principals derive limits from their issuer.
func ValidateTemplateReferences(ctx context.Context, q database.Queryer, project string, t authority.LimitTemplates) error {
	var names []string
	err := q.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT name FROM (
 SELECT policy->>'limit_template' name FROM olp.api_keys WHERE project_id=$1 AND workload_issuer_id IS NULL AND revoked_at IS NULL
 UNION ALL SELECT policy->'end_user_policy'->>'limit_template' FROM olp.api_keys WHERE project_id=$1 AND workload_issuer_id IS NULL AND revoked_at IS NULL
 UNION ALL SELECT limit_template FROM olp.budget_groups WHERE project_id=$1
 UNION ALL SELECT end_user_policy->>'limit_template' FROM olp.projects WHERE id=$1
 UNION ALL SELECT limit_template FROM olp.project_end_users WHERE project_id=$1 AND limit_template IS NOT NULL
 UNION ALL SELECT m->>'limit_template' FROM olp.workload_issuers i CROSS JOIN LATERAL jsonb_array_elements(i.document->'mappings') m WHERE (i.document->>'enabled')::boolean AND m->>'project_id'=$1::text
 ) refs WHERE name IS NOT NULL)`, project).Scan(&names)
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, ok := t[name]; !ok {
			return problem.Fail(409, "template_in_use", "A referenced template cannot be removed; detach its members first.")
		}
	}
	return nil
}

func CheckLimitTemplates(ctx context.Context, q database.Queryer, project *string, names ...*string) error {
	used := false
	for _, name := range names {
		if name != nil {
			used = true
		}
	}
	if !used {
		return nil
	}
	if project == nil {
		return problem.Invalid("limit_template", "Templates require a project.")
	}
	var templates authority.LimitTemplates
	if err := q.QueryRow(ctx, "SELECT limit_templates FROM olp.projects WHERE id=$1", *project).Scan(&templates); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := templates.Resolve(name, authority.AdmissionLimits{}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) projectLimitTemplates(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var templates authority.LimitTemplates
	return s.readProjectPolicyColumn(r, p, "limit_templates", "templates", &templates)
}

func (s *Server) putProjectLimitTemplates(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		Templates authority.LimitTemplates `json:"templates"`
	}
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Templates == nil {
		return httpkit.Reply{}, problem.Invalid("templates", "Provide the template map, including an empty object to clear unused templates.")
	}
	normalized, err := input.Templates.Normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	return UpdateProjectPolicy(s.access, r, id, "project.limit_templates.update",
		func(tx pgx.Tx, cur Policies) (Policies, error) {
			if err := ValidateTemplateReferences(r.Context(), tx, id, normalized); err != nil {
				return Policies{}, err
			}
			cur.Templates = normalized
			return cur, nil
		},
		detailPolicyReply("templates", normalized),
	)
}
