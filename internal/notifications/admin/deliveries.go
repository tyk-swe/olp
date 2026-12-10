package admin

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type notificationDeliveryListItem struct {
	Accrued             *string         `json:"accrued"`
	APIKeyID            *string         `json:"api_key_id"`
	APIKeyName          json.RawMessage `json:"api_key_name"`
	Attempts            int32           `json:"attempts"`
	CreatedAt           string          `json:"created_at"`
	CredentialVersion   json.RawMessage `json:"credential_version"`
	CredentialVersionID *string         `json:"credential_version_id"`
	Currency            *string         `json:"currency"`
	DedupKey            *string         `json:"dedup_key"`
	DeliveredAt         *string         `json:"delivered_at"`
	DueAt               *string         `json:"due_at"`
	Event               string          `json:"event"`
	Evidence            json.RawMessage `json:"evidence"`
	ID                  string          `json:"id"`
	LastAttemptAt       *string         `json:"last_attempt_at"`
	LastErrorCode       *string         `json:"last_error_code"`
	Limit               *string         `json:"limit"`
	ProjectID           *string         `json:"project_id"`
	ProviderID          json.RawMessage `json:"provider_id"`
	ProviderName        json.RawMessage `json:"provider_name"`
	Reason              *string         `json:"reason"`
	Resolved            bool            `json:"resolved"`
	RuleID              string          `json:"rule_id"`
	RuleName            string          `json:"rule_name"`
	Status              string          `json:"status"`
	ThresholdPercent    *int32          `json:"threshold_percent"`
	WindowID            *int64          `json:"window_id"`
}

const listDeliveriesSQL = `SELECT v.accrued::text,v.api_key_id::text,v.payload->'api_key_name',
	v.attempts,to_json(v.created_at)#>>'{}',v.payload->'credential_version',
	v.credential_id::text,to_json(v.currency)#>>'{}',v.dedup_key,
	to_json(v.delivered_at)#>>'{}',to_json(v.due_at)#>>'{}',COALESCE(v.event,r.event),
	v.payload,v.id::text,to_json(v.last_attempt_at)#>>'{}',
	v.last_error_code,v.limit_amount::text,r.project_id::text,
	v.payload->'provider_id',v.payload->'provider_name',v.reason,
	v.resolved,v.rule_id::text,r.name,
	v.status,v.threshold_percent,v.window_id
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

func (s *API) notificationDeliveries(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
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
	items, err := database.QueryRows[notificationDeliveryListItem](r.Context(), s.access.Pool, listDeliveriesSQL,
		page.Before, p.AllProjects, p.ProjectIDs(), ruleID, status, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item notificationDeliveryListItem) string { return item.ID }), nil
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
