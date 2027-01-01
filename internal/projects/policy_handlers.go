package projects

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
)

func (s *Server) readProjectPolicyColumn(r *http.Request, p authz.Principal, columnExpr, replyField string, scanTarget any) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&id, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var etag string
	if err = s.access.Pool.QueryRow(r.Context(), "SELECT "+columnExpr+",etag::text FROM olp.projects WHERE id=$1", id).Scan(scanTarget, &etag); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(map[string]any{replyField: scanTarget, "etag": etag}, etag), nil
}

func UpdateProjectPolicy(
	srv *access.Server,
	r *http.Request,
	id string,
	action string,
	mutate func(tx pgx.Tx, current Policies) (Policies, error),
	reply func(tx pgx.Tx, etag string) (httpkit.Reply, error),
) (httpkit.Reply, error) {
	return access.Transact(srv, r, access.Row("projects", id).Authority(), LockPolicies(r, id), func(tx pgx.Tx, _ authz.Principal, current LockedPolicies) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		next, err := mutate(tx, current.Policies)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag, err := WritePolicies(r.Context(), tx, id, next)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		res, err := reply(tx, etag)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return res, access.Event{Action: action, Resource: "project", ID: id}, nil
	})
}

func detailPolicyReply(field string, value any) func(pgx.Tx, string) (httpkit.Reply, error) {
	return func(_ pgx.Tx, etag string) (httpkit.Reply, error) {
		return httpkit.Detail(map[string]any{field: value, "etag": etag}, etag), nil
	}
}

func decodeProjectPolicyPut[T any](r *http.Request, invalidMessage string) (string, *T, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return "", nil, err
	}
	var body struct {
		Policy json.RawMessage `json:"policy"`
	}
	if err = httpkit.Decode(r, &body); err != nil {
		return "", nil, err
	}
	if len(body.Policy) == 0 {
		return "", nil, problem.Invalid("policy", "A policy or explicit null is required.")
	}
	var policy *T
	if err = oif.DecodeStrict(body.Policy, &policy); err != nil {
		return "", nil, problem.Invalid("policy", invalidMessage)
	}
	return id, policy, nil
}

func (s *Server) projectAttributionPolicy(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var policy json.RawMessage
	return s.readProjectPolicyColumn(r, p, "COALESCE(attribution_policy,'null'::jsonb)", "policy", &policy)
}

func (s *Server) putProjectAttributionPolicy(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, policy, err := decodeProjectPolicyPut[attribution.Policy](r, "The attribution policy is invalid.")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = attribution.ValidatePolicy(policy); err != nil {
		return httpkit.Reply{}, err
	}
	return UpdateProjectPolicy(s.access, r, id, "project.attribution_policy.update",
		func(_ pgx.Tx, cur Policies) (Policies, error) {
			cur.Attribution = policy
			return cur, nil
		},
		detailPolicyReply("policy", policy),
	)
}

func (s *Server) projectEndUserPolicy(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var policy json.RawMessage
	return s.readProjectPolicyColumn(r, p, "COALESCE(end_user_policy,'null'::jsonb)", "policy", &policy)
}

func (s *Server) putProjectEndUserPolicy(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, policy, err := decodeProjectPolicyPut[authority.EndUserPolicy](r, "The end-user policy is invalid.")
	if err != nil {
		return httpkit.Reply{}, err
	}
	normalized, err := policy.Normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	return UpdateProjectPolicy(s.access, r, id, "project.end_user_policy.update",
		func(tx pgx.Tx, cur Policies) (Policies, error) {
			var template *string
			if policy != nil {
				template = policy.LimitTemplate
			}
			if err := CheckLimitTemplates(r.Context(), tx, &id, template); err != nil {
				return Policies{}, err
			}
			cur.EndUser = normalized
			return cur, nil
		},
		detailPolicyReply("policy", normalized),
	)
}

func (s *Server) projectSelfServiceKeysPolicy(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var policy json.RawMessage
	return s.readProjectPolicyColumn(r, p, "COALESCE(self_service_keys_policy,'null'::jsonb)", "policy", &policy)
}

func (s *Server) putProjectSelfServiceKeysPolicy(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, policy, err := decodeProjectPolicyPut[authority.SelfServiceKeysPolicy](r, "The self-service keys policy is invalid.")
	if err != nil {
		return httpkit.Reply{}, err
	}
	normalized, err := policy.Normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	return UpdateProjectPolicy(s.access, r, id, "project.self_service_keys_policy.update",
		func(tx pgx.Tx, cur Policies) (Policies, error) {
			if normalized != nil {
				// A disabled policy issues no keys, so organization ceilings
				// must not block turning self-service off.
				if normalized.Enabled {
					var orgGuardrails *authority.KeyGuardrailsPolicy
					err := tx.QueryRow(
						r.Context(),
						`SELECT o.key_guardrails_policy
					 FROM olp.projects p
					 JOIN olp.organizations o ON o.id = p.organization_id
					 WHERE p.id = $1`,
						id,
					).Scan(&orgGuardrails)
					if err != nil && !errors.Is(err, pgx.ErrNoRows) {
						return Policies{}, err
					}
					if err := orgGuardrails.ValidateSelfServicePolicy(normalized); err != nil {
						return Policies{}, err
					}
				}
				if err := CheckLimitTemplates(r.Context(), tx, &id, normalized.DefaultLimitTemplate); err != nil {
					return Policies{}, err
				}
				for _, group := range normalized.AllowedRouteGroups {
					if _, ok := cur.RouteGroups[group]; !ok {
						return Policies{}, problem.Invalid("allowed_route_groups", "Every referenced route group must exist in the project.")
					}
				}
				if err := ValidateRouteReferences(r.Context(), tx, normalized.AllowedRoutes, &id); err != nil {
					return Policies{}, err
				}
				if normalized.DefaultBudgetGroupID != nil {
					var groupProject *string
					if err := tx.QueryRow(r.Context(), "SELECT project_id::text FROM olp.budget_groups WHERE id=$1 AND retired_at IS NULL", *normalized.DefaultBudgetGroupID).Scan(&groupProject); err != nil {
						return Policies{}, problem.Invalid("default_budget_group_id", "Default budget group must exist in this project.")
					}
					if groupProject == nil || *groupProject != id {
						return Policies{}, problem.Invalid("default_budget_group_id", "Default budget group must belong to this project.")
					}
				}
			}
			cur.SelfServiceKeys = normalized
			return cur, nil
		},
		detailPolicyReply("policy", normalized),
	)
}
