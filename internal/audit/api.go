package audit

import (
	"encoding/json"
	"net/http"
	"net/netip"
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
	a.server.Stream(mux, "GET /api/v1/audit/export.csv", a.exportCSV)
	a.server.Stream(mux, "GET /api/v1/audit/export.jsonl", a.exportJSONL)
}

type auditListItem struct {
	Action                 string          `json:"action"`
	ActorEmail             *string         `json:"actor_email"`
	ActorLabel             *string         `json:"actor_label"`
	ActorManagementTokenID *string         `json:"actor_management_token_id"`
	ActorType              string          `json:"actor_type"`
	ActorUserID            *string         `json:"actor_user_id"`
	AfterValue             json.RawMessage `json:"after_value"`
	BeforeValue            json.RawMessage `json:"before_value"`
	ID                     string          `json:"id"`
	OccurredAt             string          `json:"occurred_at"`
	Outcome                string          `json:"outcome"`
	ResourceID             *string         `json:"resource_id"`
	ResourceType           string          `json:"resource_type"`
	SourceIP               *string         `json:"source_ip"`
	UserAgentFamily        *string         `json:"user_agent_family"`
}

type auditFilters struct {
	action                 string
	resourceType           string
	resourceID             string
	actorType              string
	actorUserID            any
	actorManagementTokenID any
	sourceIP               string
	outcome                string
	after                  *time.Time
	before                 *time.Time
}

func parseAuditFilters(r *http.Request) (auditFilters, error) {
	var (
		f   auditFilters
		err error
	)
	q := r.URL.Query()
	f.outcome = q.Get("outcome")
	if f.outcome != "" && f.outcome != "success" && f.outcome != "failure" {
		return auditFilters{}, problem.Invalid("outcome", "Use success or failure.")
	}
	f.actorType = q.Get("actor_type")
	if f.actorType != "" && f.actorType != "user" && f.actorType != "management_token" && f.actorType != "system" {
		return auditFilters{}, problem.Invalid("actor_type", "Use user, management_token, or system.")
	}
	if raw := q.Get("actor_user_id"); raw != "" {
		f.actorUserID, err = ids.Parse(raw)
		if err != nil {
			return auditFilters{}, err
		}
	}
	if raw := q.Get("actor_management_token_id"); raw != "" {
		f.actorManagementTokenID, err = ids.Parse(raw)
		if err != nil {
			return auditFilters{}, err
		}
	}
	if raw := strings.TrimSpace(q.Get("source_ip")); raw != "" {
		if len(raw) > 200 || strings.ContainsAny(raw, "\r\n") {
			return auditFilters{}, problem.Invalid("source_ip", "Invalid source IP filter.")
		}
		if _, err := netip.ParseAddr(raw); err != nil {
			return auditFilters{}, problem.Invalid("source_ip", "Use a valid IPv4 or IPv6 address.")
		}
		f.sourceIP = raw
	}
	f.after, err = httpkit.OptionalTime(q.Get("occurred_after"), "occurred_after")
	if err != nil {
		return auditFilters{}, err
	}
	f.before, err = httpkit.OptionalTime(q.Get("occurred_before"), "occurred_before")
	if err != nil {
		return auditFilters{}, err
	}
	if f.after != nil && f.before != nil && f.after.After(*f.before) {
		return auditFilters{}, problem.Invalid("occurred_before", "The end must follow the start.")
	}
	for _, key := range []string{"action", "resource_type", "resource_id"} {
		if len(q.Get(key)) > 200 || strings.ContainsAny(q.Get(key), "\r\n") {
			return auditFilters{}, problem.Invalid(key, "Invalid audit filter.")
		}
	}
	f.action = q.Get("action")
	f.resourceType = q.Get("resource_type")
	f.resourceID = q.Get("resource_id")
	return f, nil
}

const auditSelectColumns = `SELECT a.action,u.email,COALESCE(u.email,t.name),
	a.actor_management_token_id::text,CASE WHEN a.actor_user_id IS NOT NULL THEN 'user' WHEN a.actor_management_token_id IS NOT NULL THEN 'management_token' ELSE 'system' END,a.actor_user_id::text,
	a.after_value,a.before_value,
	a.id::text,to_json(a.occurred_at)#>>'{}',a.outcome,
	a.resource_id,a.resource_type,a.source_ip,
	a.user_agent_family
        FROM olp.audit a LEFT JOIN olp.users u ON u.id=a.actor_user_id LEFT JOIN olp.management_tokens t ON t.id=a.actor_management_token_id`

const auditFilterPredicates = `($1='' OR a.action=$1)
        AND ($2='' OR a.resource_type=$2)
        AND ($3='' OR a.resource_id=$3)
        AND ($4='' OR ($4='user' AND a.actor_user_id IS NOT NULL) OR ($4='management_token' AND a.actor_management_token_id IS NOT NULL) OR ($4='system' AND a.actor_user_id IS NULL AND a.actor_management_token_id IS NULL))
        AND ($5::uuid IS NULL OR a.actor_user_id=$5)
        AND ($6::uuid IS NULL OR a.actor_management_token_id=$6)
        AND ($7='' OR a.source_ip=$7)
        AND ($8='' OR a.outcome=$8)
        AND ($9::timestamptz IS NULL OR a.occurred_at>=$9)
        AND ($10::timestamptz IS NULL OR a.occurred_at<=$10)`

func (f auditFilters) args() []any {
	return []any{
		f.action,
		f.resourceType,
		f.resourceID,
		f.actorType,
		f.actorUserID,
		f.actorManagementTokenID,
		f.sourceIP,
		f.outcome,
		f.after,
		f.before,
	}
}

func (a *API) list(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	filters, err := parseAuditFilters(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	args := append(filters.args(), page.Before, page.Limit+1)
	items, err := database.QueryRows[auditListItem](r.Context(), a.server.Pool, auditSelectColumns+`
        WHERE `+auditFilterPredicates+` AND a.id<$11
        ORDER BY a.id DESC LIMIT $12`, args...)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item auditListItem) string { return item.ID }), nil
}
