package access

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type AuditAPI struct{ server *Server }

func NewAuditAPI(server *Server) *AuditAPI { return &AuditAPI{server: server} }

func (a *AuditAPI) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/audit", a.list)
}

type auditListItem struct {
	Action                 string  `json:"action"`
	ActorEmail             *string `json:"actor_email"`
	ActorLabel             *string `json:"actor_label"`
	ActorManagementTokenID *string `json:"actor_management_token_id"`
	ActorType              string  `json:"actor_type"`
	ActorUserID            *string `json:"actor_user_id"`
	ID                     string  `json:"id"`
	OccurredAt             string  `json:"occurred_at"`
	Outcome                string  `json:"outcome"`
	ResourceID             *string `json:"resource_id"`
	ResourceType           string  `json:"resource_type"`
	SourceIP               *string `json:"source_ip"`
	UserAgentFamily        *string `json:"user_agent_family"`
}

func (a *AuditAPI) list(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var err error
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	q := r.URL.Query()
	outcome := q.Get("outcome")
	if outcome != "" && outcome != "success" && outcome != "failure" {
		return httpkit.Reply{}, problem.Invalid("outcome", "Use success or failure.")
	}
	var actor any
	if raw := q.Get("actor_user_id"); raw != "" {
		actor, err = ids.Parse(raw)
		if err != nil {
			return httpkit.Reply{}, err
		}
	}
	after, err := auditTimeFilter(q, "occurred_after")
	if err != nil {
		return httpkit.Reply{}, err
	}
	before, err := auditTimeFilter(q, "occurred_before")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if after != nil && before != nil && after.After(*before) {
		return httpkit.Reply{}, problem.Invalid("occurred_before", "The end must follow the start.")
	}
	for _, key := range []string{"action", "resource_type", "resource_id"} {
		if len(q.Get(key)) > 200 || strings.ContainsAny(q.Get(key), "\r\n") {
			return httpkit.Reply{}, problem.Invalid(key, "Invalid audit filter.")
		}
	}
	items, err := database.QueryRows[auditListItem](r.Context(), a.server.Pool, `SELECT a.action,u.email,COALESCE(u.email,t.name),
	a.actor_management_token_id::text,CASE WHEN a.actor_user_id IS NOT NULL THEN 'user' WHEN a.actor_management_token_id IS NOT NULL THEN 'management_token' ELSE 'system' END,a.actor_user_id::text,
	a.id::text,to_json(a.occurred_at)#>>'{}',a.outcome,
	a.resource_id,a.resource_type,a.source_ip,
	a.user_agent_family
        FROM olp.audit a LEFT JOIN olp.users u ON u.id=a.actor_user_id LEFT JOIN olp.management_tokens t ON t.id=a.actor_management_token_id
        WHERE a.id<$1 AND ($2='' OR a.action=$2) AND ($3='' OR a.resource_type=$3) AND ($4='' OR a.resource_id=$4) AND ($5::uuid IS NULL OR a.actor_user_id=$5) AND ($6='' OR a.outcome=$6) AND ($7::timestamptz IS NULL OR a.occurred_at>=$7) AND ($8::timestamptz IS NULL OR a.occurred_at<=$8)
        ORDER BY a.id DESC LIMIT $9`, page.Before, q.Get("action"), q.Get("resource_type"), q.Get("resource_id"), actor, outcome, after, before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item auditListItem) string { return item.ID }), nil
}

func auditTimeFilter(query url.Values, key string) (*time.Time, error) {
	raw := query.Get(key)
	if raw == "" {
		return nil, nil
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, problem.Invalid(key, "Use an RFC3339 date and time.")
	}
	return &value, nil
}

const auditResourceProjectSQL = `SELECT (CASE $1::text
 WHEN 'project' THEN (SELECT p.id FROM olp.projects p WHERE p.id=$2::uuid)
 WHEN 'api_key' THEN (SELECT k.project_id FROM olp.api_keys k WHERE k.id=$2::uuid)
 WHEN 'budget_group' THEN (SELECT g.project_id FROM olp.budget_groups g WHERE g.id=$2::uuid)
 WHEN 'provider_resource' THEN (SELECT COALESCE(k.project_id,p.project_id,rt.project_id) FROM olp.provider_resources r JOIN olp.api_keys k ON k.id=r.api_key_id JOIN olp.providers p ON p.id=r.provider_id LEFT JOIN olp.routes rt ON rt.slug=r.route_slug WHERE r.id=$2::uuid)
 WHEN 'provider' THEN (SELECT p.project_id FROM olp.providers p WHERE p.id=$2::uuid)
 WHEN 'provider_credential' THEN (SELECT p.project_id FROM olp.provider_credentials c JOIN olp.providers p ON p.id=c.provider_id WHERE c.id=$2::uuid)
 WHEN 'provider_slot' THEN (SELECT p.project_id FROM olp.provider_slots s JOIN olp.providers p ON p.id=s.provider_id WHERE s.id=$2::uuid)
 WHEN 'provider_model' THEN (SELECT p.project_id FROM olp.provider_models m JOIN olp.providers p ON p.id=m.provider_id WHERE m.id=$2::uuid)
 WHEN 'route' THEN (SELECT r.project_id FROM olp.routes r WHERE r.id=$2::uuid)
 WHEN 'route_draft' THEN (SELECT d.project_id FROM olp.route_drafts d WHERE d.id=$2::uuid)
 WHEN 'route_revision' THEN (SELECT r.project_id FROM olp.route_revisions rr JOIN olp.routes r ON r.id=rr.route_id WHERE rr.id=$2::uuid)
 WHEN 'notification_destination' THEN (SELECT d.project_id FROM olp.notification_destinations d WHERE d.id=$2::uuid)
 WHEN 'notification_rule' THEN (SELECT r.project_id FROM olp.notification_rules r WHERE r.id=$2::uuid)
 WHEN 'export_sink' THEN (SELECT s.project_id FROM olp.export_sinks s WHERE s.id=$2::uuid)
 WHEN 'sink' THEN (SELECT s.project_id FROM olp.managed_export_sinks s WHERE s.id=$2::uuid)
 WHEN 'mcp_server' THEN (SELECT s.project_id FROM olp.mcp_servers s WHERE s.id=$2::uuid)
 WHEN 'retrieval_binding' THEN (SELECT b.project_id FROM olp.retrieval_bindings b WHERE b.id=$2::uuid)
 WHEN 'capture_policy' THEN (SELECT p.project_id FROM olp.capture_policies p WHERE p.id=$2::uuid)
 END)::text`
