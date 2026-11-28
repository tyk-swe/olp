package notifications

import (
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const listDeliveriesSQL = `SELECT jsonb_build_object('api_key_id',v.api_key_id,'api_key_name',v.payload->'api_key_name','due_at',v.due_at,'reason',v.reason,'id',v.id,'rule_id',v.rule_id,'rule_name',r.name,'project_id',r.project_id,'event',COALESCE(v.event,r.event),'dedup_key',v.dedup_key,'resolved',v.resolved,'evidence',v.payload,'window_id',v.window_id,'threshold_percent',v.threshold_percent,'accrued',v.accrued::text,'limit',v.limit_amount::text,'currency',v.currency,'provider_id',v.payload->'provider_id','provider_name',v.payload->'provider_name','credential_version_id',v.credential_id,'credential_version',v.payload->'credential_version','status',v.status,'attempts',v.attempts,'last_error_code',v.last_error_code,'created_at',v.created_at,'last_attempt_at',v.last_attempt_at,'delivered_at',v.delivered_at)
 FROM olp.notification_deliveries v
 JOIN olp.notification_rules r ON r.id=v.rule_id
 WHERE v.id<$1::uuid AND ($2 OR r.project_id=ANY($3::uuid[]))
 AND ($4::uuid IS NULL OR v.rule_id=$4) AND ($5::text IS NULL OR v.status=$5)
 ORDER BY v.id DESC LIMIT $6`

var listableStatuses = map[contract.NotificationDeliveryStatus]bool{
	contract.NotificationDeliveryStatusPending:   true,
	contract.NotificationDeliveryStatusDelivered: true,
	contract.NotificationDeliveryStatusFailed:    true,
}

func (s *Server) notificationDeliveries(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	query := r.URL.Query()
	ruleID, err := deliveryRule(strings.TrimSpace(query.Get("rule_id")))
	if err != nil {
		return httpkit.Reply{}, err
	}
	status, err := deliveryStatus(contract.NotificationDeliveryStatus(strings.TrimSpace(query.Get("status"))))
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryJSON(r.Context(), s.access.Pool, listDeliveriesSQL,
		page.Before, p.AllProjects, p.ProjectIDs(), ruleID, status, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReply(items, page)
}

func deliveryRule(raw string) (*string, error) {
	if raw == "" {
		return nil, nil
	}
	id, err := ids.Parse(raw)
	if err != nil {
		return nil, problem.Invalid("rule_id", "Use a valid rule identifier.")
	}
	return &id, nil
}

func deliveryStatus(raw contract.NotificationDeliveryStatus) (*contract.NotificationDeliveryStatus, error) {
	if raw == "" {
		return nil, nil
	}
	if !listableStatuses[raw] {
		return nil, problem.Invalid("status", "Use pending, delivered, or failed.")
	}
	return &raw, nil
}
