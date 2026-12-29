package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type alertFindingItem struct {
	CreatedAt        string          `json:"created_at"`
	ETag             string          `json:"etag"`
	Event            string          `json:"event"`
	Evidence         json.RawMessage `json:"evidence"`
	FirstTriggeredAt string          `json:"first_triggered_at"`
	ID               string          `json:"id"`
	IncidentKey      string          `json:"incident_key"`
	LastTriggeredAt  string          `json:"last_triggered_at"`
	ProjectID        *string         `json:"project_id"`
	ProjectName      *string         `json:"project_name"`
	ResolvedAt       *string         `json:"resolved_at"`
	RuleID           string          `json:"rule_id"`
	RuleName         string          `json:"rule_name"`
	Status           string          `json:"status"`
	Subject          string          `json:"subject"`
	TriagedAt        *string         `json:"triaged_at"`
	TriagedBy        *string         `json:"triaged_by"`
	TriagedByEmail   *string         `json:"triaged_by_email"`
	UpdatedAt        string          `json:"updated_at"`
}

type alertFindingCountResponse struct {
	OpenCount int32 `json:"open_count"`
}

var alertFindingStatuses = map[contract.AlertFindingStatus]bool{
	contract.AlertFindingStatusOpen:      true,
	contract.AlertFindingStatusResolved:  true,
	contract.AlertFindingStatusDismissed: true,
}

var alertFindingPatchFields = map[string]string{
	"status": "Use open, resolved, or dismissed.",
}

var alertFindings = resource{
	table:        "alert_findings",
	parameter:    "alert_finding_id",
	kind:         "alert_finding",
	path:         "/api/v1/notifications/alerts/",
	documentsSQL: alertFindingDocumentsSQL,
	lockSQL:      lockAlertFindingSQL,
}

func (s *API) listAlertFindings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	query := r.URL.Query()
	status, err := parseAlertStatusFilter(strings.TrimSpace(query.Get("status")))
	if err != nil {
		return httpkit.Reply{}, err
	}
	event, err := parseAlertEventFilter(strings.TrimSpace(query.Get("event")))
	if err != nil {
		return httpkit.Reply{}, err
	}
	projectID, err := parseAlertProjectFilter(strings.TrimSpace(query.Get("project_id")))
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[alertFindingItem](r.Context(), s.access.Pool, listAlertFindingsSQL,
		page.Before, p.AllProjects, p.ProjectIDs(), status, event, projectID, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item alertFindingItem) string { return item.ID }), nil
}

func (s *API) countOpenAlertFindings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var count int32
	if err := s.access.Pool.QueryRow(r.Context(), openAlertFindingsCountSQL, p.AllProjects, p.ProjectIDs()).Scan(&count); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(alertFindingCountResponse{OpenCount: count}), nil
}

func (s *API) updateAlertFinding(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	patch, err := decodePatch(r, "alert_finding", "Unknown alert finding field.", alertFindingPatchFields)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var nextStatus contract.AlertFindingStatus
	if err := json.Unmarshal(patch["status"], &nextStatus); err != nil || !alertFindingStatuses[nextStatus] {
		return httpkit.Reply{}, problem.Invalid("status", alertFindingPatchFields["status"])
	}
	id, err := httpkit.IDParam(r, alertFindings.parameter)
	if err != nil {
		return httpkit.Reply{}, err
	}
	lock := func(tx pgx.Tx, p authz.Principal) (revision, error) {
		return alertFindings.lockForChange(r.Context(), tx, p, id)
	}
	change := func(tx pgx.Tx, p authz.Principal, locked revision) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, locked.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := applyAlertFindingStatus(r.Context(), tx, id, nextStatus, p.UserID(), ids.New()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		updated, err := alertFindings.find(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(updated.body, updated.etag),
			access.Event{Action: "alert_finding.update", Resource: "alert_finding", ID: id, Project: locked.projectID}, nil
	}
	return access.Transact(s.access, r, access.ProjectRow(alertFindings.table, id), lock, change)
}

func applyAlertFindingStatus(ctx context.Context, tx pgx.Tx, id string, status contract.AlertFindingStatus, actorID, etag string) error {
	_, err := tx.Exec(ctx, updateAlertFindingStatusSQL, id, string(status), actorID, etag)
	return err
}

func parseAlertStatusFilter(raw string) (*string, error) {
	if raw == "" {
		return nil, nil
	}
	status := contract.AlertFindingStatus(raw)
	if !alertFindingStatuses[status] {
		return nil, problem.Invalid("status", alertFindingPatchFields["status"])
	}
	s := string(status)
	return &s, nil
}

func parseAlertEventFilter(raw string) (*string, error) {
	if raw == "" {
		return nil, nil
	}
	if _, ok := notifications.LookupRuleEvent(notifications.Event(raw)); !ok {
		return nil, problem.Invalid("event", "Use a supported notification event.")
	}
	return &raw, nil
}

func parseAlertProjectFilter(raw string) (*string, error) {
	if raw == "" {
		return nil, nil
	}
	id, err := ids.Parse(raw)
	if err != nil {
		return nil, problem.Invalid("project_id", "Use a valid project identifier.")
	}
	return &id, nil
}

const alertFindingFrom = ` FROM olp.alert_findings f
 JOIN olp.notification_rules r ON r.id=f.rule_id
 LEFT JOIN olp.projects p ON p.id=f.project_id
 LEFT JOIN olp.users u ON u.id=f.triaged_by`

const listAlertFindingsSQL = `SELECT to_json(f.created_at)#>>'{}',f.etag::text,f.event,
 f.evidence,to_json(f.first_triggered_at)#>>'{}',f.id::text,
 f.incident_key,to_json(f.last_triggered_at)#>>'{}',f.project_id::text,
 p.name,to_json(f.resolved_at)#>>'{}',f.rule_id::text,
 r.name,f.status,f.subject,
 to_json(f.triaged_at)#>>'{}',f.triaged_by::text,u.email,
 to_json(f.updated_at)#>>'{}'` + alertFindingFrom + `
 WHERE f.id<$1::uuid
 AND ($2 OR f.project_id=ANY($3::uuid[]))
 AND ($4::text IS NULL OR f.status=$4)
 AND ($5::text IS NULL OR f.event=$5)
 AND ($6::uuid IS NULL OR f.project_id=$6)
 ORDER BY f.id DESC LIMIT $7`

const alertFindingDocumentsSQL = `SELECT f.id,f.project_id,f.etag,jsonb_build_object(
 'id',f.id,'rule_id',f.rule_id,'rule_name',r.name,'event',f.event,
 'project_id',f.project_id,'project_name',p.name,'subject',f.subject,
 'incident_key',f.incident_key,'status',f.status,'evidence',f.evidence,
 'etag',f.etag,'first_triggered_at',f.first_triggered_at,'last_triggered_at',f.last_triggered_at,
 'resolved_at',f.resolved_at,'triaged_by',f.triaged_by,'triaged_by_email',u.email,
 'triaged_at',f.triaged_at,'created_at',f.created_at,'updated_at',f.updated_at) AS document` + alertFindingFrom

const lockAlertFindingSQL = `SELECT etag::text,project_id::text FROM olp.alert_findings WHERE id=$1 FOR UPDATE`

const openAlertFindingsCountSQL = `SELECT count(*)::int FROM olp.alert_findings
 WHERE status='open' AND ($1 OR project_id=ANY($2::uuid[]))`

const updateAlertFindingStatusSQL = `UPDATE olp.alert_findings
 SET status=$2,
  resolved_at=CASE WHEN $2='resolved' THEN COALESCE(resolved_at,now()) WHEN $2='open' THEN NULL ELSE resolved_at END,
  triaged_by=$3::uuid,
  triaged_at=now(),
  etag=$4::uuid,
  updated_at=now()
 WHERE id=$1`
