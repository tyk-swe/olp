package audit

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type API struct{ server *access.Server }

func NewAPI(server *access.Server) *API { return &API{server: server} }

func (a *API) Register(mux *http.ServeMux) {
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

func (a *API) list(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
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
