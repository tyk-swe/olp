package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/notifications"
)

type ruleInput struct {
	Name             string                      `json:"name"`
	ProjectID        *string                     `json:"project_id"`
	Event            contract.NotificationEvent  `json:"event"`
	SubjectKind      *contract.BudgetSubjectKind `json:"subject_kind"`
	SubjectID        *string                     `json:"subject_id"`
	WindowKind       *contract.BudgetWindowKind  `json:"window_kind"`
	ThresholdPercent *int                        `json:"threshold_percent"`
	DestinationID    *string                     `json:"destination_id"`
	Enabled          *bool                       `json:"enabled"`
	Configuration    json.RawMessage             `json:"configuration"`
}

var rulePatchFields = map[string]string{
	"name":              "Use a non-empty rule name.",
	"subject_kind":      "Use api_key, budget_group, installation, organization or project.",
	"subject_id":        "Use a valid subject identifier.",
	"window_kind":       "Use day, week or month.",
	"threshold_percent": "Use a threshold from 1 to 100.",
	"destination_id":    "Use a valid destination identifier.",
	"enabled":           "Use true or false.",
	"configuration":     "Use a configuration object.",
	"silence":           "Send UTC start and end timestamps or null to cancel.",
}

type ruleSubject struct {
	kind    contract.BudgetSubjectKind
	id      string
	window  contract.BudgetWindowKind
	percent int
}

type subjectColumns struct {
	kind, id, window *string
	percent          *int
}

func (s ruleSubject) columns() subjectColumns {
	if s.id == "" {
		return subjectColumns{}
	}
	kind := string(s.kind)
	cols := subjectColumns{kind: &kind, id: &s.id}
	if s.window != "" {
		window := string(s.window)
		cols.window = &window
		cols.percent = &s.percent
	}
	return cols
}

type ruleTarget struct {
	name          string
	projectID     *string
	event         contract.NotificationEvent
	subject       ruleSubject
	destinationID *string
	enabled       bool
	configuration json.RawMessage
}

func parseRule(input ruleInput, projectID *string) (ruleTarget, error) {
	if err := problem.ValidateText("name", input.Name, nameLimit); err != nil {
		return ruleTarget{}, err
	}
	spec, ok := notifications.LookupRuleEvent(notifications.Event(input.Event))
	if !ok {
		return ruleTarget{}, problem.Invalid("event", "Use a supported notification event.")
	}
	subject, err := parseSubject(spec.Subject, input)
	if err != nil {
		return ruleTarget{}, err
	}
	if spec.Subject == notifications.NoSubject && projectID != nil && !spec.ProjectScoped {
		return ruleTarget{}, problem.Invalid("project_id", "This notification event is installation-wide.")
	}
	if spec.ProjectRequired && projectID == nil {
		return ruleTarget{}, problem.Invalid("project_id", "This notification event requires a project.")
	}
	configuration, err := spec.Normalize(input.Configuration)
	if err != nil {
		return ruleTarget{}, problem.Invalid("configuration", "The rule configuration is invalid for its event.")
	}
	var destinationID *string
	if input.DestinationID != nil && strings.TrimSpace(*input.DestinationID) != "" {
		parsed, err := ids.Parse(*input.DestinationID)
		if err != nil {
			return ruleTarget{}, problem.Invalid("destination_id", "Use a valid destination identifier.")
		}
		destinationID = &parsed
	}
	return ruleTarget{
		name: strings.TrimSpace(input.Name), projectID: projectID, event: input.Event, subject: subject,
		destinationID: destinationID, enabled: input.Enabled == nil || *input.Enabled, configuration: configuration,
	}, nil
}

func parseSubject(shape notifications.SubjectShape, input ruleInput) (ruleSubject, error) {
	switch shape {
	case notifications.BudgetSubject:
		return parseBudgetWatch(input)
	case notifications.KeySubject:
		if input.SubjectKind == nil || *input.SubjectKind != contract.BudgetSubjectKindApiKey ||
			input.SubjectID == nil || input.WindowKind != nil || input.ThresholdPercent != nil {
			return ruleSubject{}, problem.Invalid("subject_id", "Key reminders require an API key and no budget window or threshold.")
		}
		id, err := ids.Parse(*input.SubjectID)
		if err != nil {
			return ruleSubject{}, problem.Invalid("subject_id", "Use a valid subject identifier.")
		}
		return ruleSubject{kind: contract.BudgetSubjectKindApiKey, id: id}, nil
	}
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"subject_kind", input.SubjectKind != nil}, {"subject_id", input.SubjectID != nil},
		{"window_kind", input.WindowKind != nil}, {"threshold_percent", input.ThresholdPercent != nil},
	} {
		if field.set {
			return ruleSubject{}, problem.Invalid(field.name, "This notification event has no subject, window or threshold.")
		}
	}
	return ruleSubject{}, nil
}

func parseBudgetWatch(input ruleInput) (ruleSubject, error) {
	if input.SubjectKind == nil || !input.SubjectKind.Valid() {
		return ruleSubject{}, problem.Invalid("subject_kind", "Use api_key, budget_group, installation, organization or project.")
	}
	if input.WindowKind == nil || !input.WindowKind.Valid() {
		return ruleSubject{}, problem.Invalid("window_kind", "Use day, week or month.")
	}
	if input.ThresholdPercent == nil || *input.ThresholdPercent < 1 || *input.ThresholdPercent > 100 {
		return ruleSubject{}, problem.Invalid("threshold_percent", "Use a threshold from 1 to 100.")
	}
	if input.SubjectID == nil {
		return ruleSubject{}, problem.Invalid("subject_id", "Use a valid subject identifier.")
	}
	id, err := ids.Parse(*input.SubjectID)
	if err != nil {
		return ruleSubject{}, problem.Invalid("subject_id", "Use a valid subject identifier.")
	}
	return ruleSubject{kind: *input.SubjectKind, id: id, window: *input.WindowKind, percent: *input.ThresholdPercent}, nil
}

func checkReferences(ctx context.Context, tx pgx.Tx, t ruleTarget) error {
	if t.subject.id != "" {
		found, err := ruleReferenceExists(ctx, tx, subjectReferenceSQL[t.subject.kind], t.subject.id, t.projectID)
		if err != nil {
			return err
		}
		if !found {
			return problem.Invalid("subject_id", "The alert subject does not exist in the rule's scope.")
		}
	}
	if t.destinationID != nil {
		found, err := ruleReferenceExists(ctx, tx, destinationReferenceSQL, *t.destinationID, t.projectID)
		if err != nil {
			return err
		}
		if !found {
			return problem.Invalid("destination_id", "The notification destination does not exist in the rule's scope.")
		}
	}
	return nil
}

func enforceRuleCap(ctx context.Context, tx pgx.Tx, event contract.NotificationEvent) error {
	evaluatedEvents := notifications.EvaluatedEvents()
	if !slices.Contains(evaluatedEvents, string(event)) {
		return nil
	}
	var count int
	if err := tx.QueryRow(ctx, evaluatedRuleCountSQL, evaluatedEvents).Scan(&count); err != nil {
		return err
	}
	if count >= notifications.EvaluatedRuleLimit {
		return problem.Invalid("event", fmt.Sprintf("The installation already has %d generic notification rules.", notifications.EvaluatedRuleLimit))
	}
	return nil
}

func (s *API) createNotificationRule(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input ruleInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return create(s, r, rules, creation[ruleTarget]{plan: rulePlan(input), projectID: input.ProjectID, fingerprint: input,
		parse: func(projectID *string) (ruleTarget, error) { return parseRule(input, projectID) },
		insert: func(tx pgx.Tx, p authz.Principal, _ *string, target ruleTarget, id, etag string) error {
			if err := checkReferences(r.Context(), tx, target); err != nil {
				return err
			}
			if err := enforceRuleCap(r.Context(), tx, target.event); err != nil {
				return err
			}
			c := target.subject.columns()
			_, err := tx.Exec(r.Context(), createChannelRuleSQL, id, target.name, target.projectID, target.event,
				c.kind, c.id, c.window, c.percent, target.destinationID, target.enabled, etag, p.UserID(), target.configuration)
			return err
		}})
}

func (s *API) updateNotificationRule(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	patch, err := decodePatch(r, "rule", "Unknown notification rule field.", rulePatchFields)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.update(r, rules, replayableRulePatch(patch), func(tx pgx.Tx, row document, etag string) error {
		input, err := patchRule(row.body, patch)
		if err != nil {
			return err
		}
		target, err := parseRule(input, row.projectID)
		if err != nil {
			return err
		}
		if err := checkReferences(r.Context(), tx, target); err != nil {
			return err
		}
		silence, err := parseSilence(r.Context(), tx, target, patch["silence"])
		if err != nil {
			return err
		}
		c := target.subject.columns()
		_, err = tx.Exec(r.Context(), updateChannelRuleSQL, row.id, target.name,
			c.kind, c.id, c.window, c.percent, target.destinationID, target.enabled, etag, target.configuration,
			patch["silence"] != nil, silence.start, silence.end)
		return err
	})
}

func replayableRulePatch(patch map[string]json.RawMessage) map[string]json.RawMessage {
	if _, present := patch["silence"]; present {
		return patch
	}
	return nil
}

func patchRule(current json.RawMessage, patch map[string]json.RawMessage) (ruleInput, error) {
	var next ruleInput
	if err := json.Unmarshal(current, &next); err != nil {
		return ruleInput{}, err
	}
	if string(patch["enabled"]) == "null" {
		return ruleInput{}, problem.Invalid("enabled", rulePatchFields["enabled"])
	}
	if rawDest, present := patch["destination_id"]; present && string(rawDest) == "null" {
		next.DestinationID = nil
	}
	overlay, err := json.Marshal(patch)
	if err != nil {
		return ruleInput{}, err
	}
	if err := json.Unmarshal(overlay, &next); err != nil {
		if mismatch, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			return ruleInput{}, problem.Invalid(mismatch.Field, rulePatchFields[mismatch.Field])
		}
		return ruleInput{}, err
	}
	return next, nil
}

var rules = resource{
	table:     "notification_rules",
	parameter: "notification_rule_id", kind: "notification_rule", path: "/api/v1/notifications/rules/",
	documentsSQL: ruleDocumentsSQL, lockSQL: lockRuleSQL, remove: removeRule,
}

func removeRule(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "DELETE FROM olp.notification_rules WHERE id=$1", id)
	return err
}

func ruleReferenceExists(ctx context.Context, tx pgx.Tx, query, id string, projectID *string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, query, id, projectID).Scan(&found)
	return found, err
}

type notificationRuleListItem struct {
	Configuration    json.RawMessage `json:"configuration"`
	CreatedAt        string          `json:"created_at"`
	CreatedBy        string          `json:"created_by"`
	CreatedByEmail   string          `json:"created_by_email"`
	DestinationID    *string         `json:"destination_id"`
	DestinationName  *string         `json:"destination_name"`
	Enabled          bool            `json:"enabled"`
	ETag             string          `json:"etag"`
	Event            string          `json:"event"`
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	ProjectID        *string         `json:"project_id"`
	ProjectName      *string         `json:"project_name"`
	Silence          json.RawMessage `json:"silence"`
	SubjectID        *string         `json:"subject_id"`
	SubjectKind      *string         `json:"subject_kind"`
	SubjectName      *string         `json:"subject_name"`
	ThresholdPercent *int32          `json:"threshold_percent"`
	UpdatedAt        string          `json:"updated_at"`
	WindowKind       *string         `json:"window_kind"`
}

func (s *API) listRules(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return listNotifications(r, s.access.Pool, p, ruleListSQL, func(item notificationRuleListItem) string { return item.ID })
}

const ruleListSQL = `SELECT r.configuration,to_json(r.created_at)#>>'{}',r.created_by::text,
	u.email,r.destination_id::text,d.name,
	r.enabled,r.etag::text,r.event,
	r.id::text,r.name,r.project_id::text,
	p.name,CASE WHEN r.silence_starts_at IS NOT NULL THEN jsonb_build_object(
	 'starts_at',to_char(r.silence_starts_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
	 'ends_at',to_char(r.silence_ends_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) END,r.subject_id::text,
	r.subject_kind,COALESCE(k.name,g.name,so.name,sp.name,CASE WHEN si.id IS NOT NULL THEN 'Installation' END),r.threshold_percent,
	to_json(r.updated_at)#>>'{}',r.window_kind` + ruleFrom + ` WHERE r.id<$1 AND ($2 OR r.project_id=ANY($3::uuid[])) ORDER BY r.id DESC LIMIT $4`

const ruleDocumentsSQL = `SELECT r.id,r.project_id,r.etag,jsonb_build_object(
	'id',r.id,'name',r.name,'project_id',r.project_id,'project_name',p.name,'event',r.event,'configuration',r.configuration,
	'subject_kind',r.subject_kind,'subject_id',r.subject_id,'subject_name',COALESCE(k.name,g.name,so.name,sp.name,CASE WHEN si.id IS NOT NULL THEN 'Installation' END),
	'window_kind',r.window_kind,'threshold_percent',r.threshold_percent,'destination_id',r.destination_id,'destination_name',d.name,
	'silence',CASE WHEN r.silence_starts_at IS NOT NULL THEN jsonb_build_object(
	 'starts_at',to_char(r.silence_starts_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
	 'ends_at',to_char(r.silence_ends_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) END,
	'enabled',r.enabled,'etag',r.etag,'created_by',r.created_by,'created_by_email',u.email,'created_at',r.created_at,'updated_at',r.updated_at) AS document
` + ruleFrom

const ruleFrom = ` FROM olp.notification_rules r
 JOIN olp.users u ON u.id=r.created_by
 LEFT JOIN olp.projects p ON p.id=r.project_id
 LEFT JOIN olp.api_keys k ON r.subject_kind='api_key' AND k.id=r.subject_id
 LEFT JOIN olp.budget_groups g ON r.subject_kind='budget_group' AND g.id=r.subject_id
 LEFT JOIN olp.installation si ON r.subject_kind='installation' AND si.id=r.subject_id
 LEFT JOIN olp.organizations so ON r.subject_kind='organization' AND so.id=r.subject_id
 LEFT JOIN olp.projects sp ON r.subject_kind='project' AND sp.id=r.subject_id
 LEFT JOIN olp.notification_destinations d ON d.id=r.destination_id`

const lockRuleSQL = `SELECT etag::text,project_id::text FROM olp.notification_rules WHERE id=$1 FOR UPDATE`

const createChannelRuleSQL = `INSERT INTO olp.notification_rules(id,name,project_id,event,subject_kind,subject_id,window_kind,threshold_percent,destination_id,enabled,etag,created_by,configuration)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`

const updateChannelRuleSQL = `UPDATE olp.notification_rules r SET name=$2,subject_kind=$3,subject_id=$4,window_kind=$5,threshold_percent=$6,
 destination_id=$7,enabled=$8,etag=$9,configuration=$10,updated_at=now(),
 silence_starts_at=CASE WHEN $11 THEN $12::timestamptz WHEN EXISTS(SELECT 1 FROM olp.notification_destinations d WHERE d.id=$7 AND d.type='webhook') THEN r.silence_starts_at END,
 silence_ends_at=CASE WHEN $11 THEN $13::timestamptz WHEN EXISTS(SELECT 1 FROM olp.notification_destinations d WHERE d.id=$7 AND d.type='webhook') THEN r.silence_ends_at END
 WHERE r.id=$1`

const evaluatedRuleCountSQL = `SELECT count(*) FROM olp.notification_rules WHERE event=ANY($1)`

const destinationReferenceSQL = `SELECT EXISTS (
 SELECT 1 FROM olp.notification_destinations WHERE id=$1 AND project_id IS NOT DISTINCT FROM $2::uuid)`

var subjectReferenceSQL = map[contract.BudgetSubjectKind]string{
	contract.BudgetSubjectKindApiKey: `SELECT EXISTS (
 SELECT 1 FROM olp.api_keys WHERE id=$1 AND project_id IS NOT DISTINCT FROM $2::uuid)`,
	contract.BudgetSubjectKindBudgetGroup: `SELECT EXISTS (
 SELECT 1 FROM olp.budget_groups WHERE id=$1 AND project_id IS NOT DISTINCT FROM $2::uuid AND retired_at IS NULL)`,
	contract.BudgetSubjectKindInstallation: `SELECT EXISTS (
 SELECT 1 FROM olp.installation WHERE id=$1 AND $2::uuid IS NULL)`,
	contract.BudgetSubjectKindOrganization: `SELECT EXISTS (
 SELECT 1 FROM olp.organizations WHERE id=$1 AND $2::uuid IS NULL)`,
	contract.BudgetSubjectKindProject: `SELECT EXISTS (
 SELECT 1 FROM olp.projects WHERE id=$1 AND ($2::uuid IS NULL OR id=$2::uuid))`,
}

func rulePlan(in ruleInput) access.WritePlan {
	key := string(in.Event) + ":" + ptr.Value(in.SubjectID) + ":" + ptr.Value(in.DestinationID)
	plan := access.Create(rules.table, in.ProjectID, key)
	if slices.Contains(notifications.EvaluatedEvents(), string(in.Event)) {
		return plan.And(access.Change("notification_rule_limit", ""))
	}
	return plan
}

type ruleSilence struct {
	start, end *time.Time
}

func parseSilence(ctx context.Context, tx pgx.Tx, target ruleTarget, raw json.RawMessage) (ruleSilence, error) {
	if raw == nil {
		return ruleSilence{}, nil
	}
	if target.event != contract.NotificationEventRouteLatency || target.projectID == nil {
		return ruleSilence{}, problem.Invalid("silence", "Only project-scoped route latency webhook rules support silences.")
	}
	if string(raw) == "null" {
		return ruleSilence{}, nil
	}
	var input struct {
		StartsAt time.Time `json:"starts_at"`
		EndsAt   time.Time `json:"ends_at"`
	}
	if err := oif.DecodeStrict(raw, &input); err != nil || input.StartsAt.IsZero() || input.EndsAt.IsZero() {
		return ruleSilence{}, problem.Invalid("silence", "Send both start and end as RFC 3339 timestamps.")
	}
	start, end := input.StartsAt.UTC().Truncate(time.Microsecond), input.EndsAt.UTC().Truncate(time.Microsecond)
	if target.destinationID == nil {
		return ruleSilence{}, problem.Invalid("silence", "Only webhook destinations support silences.")
	}
	var channel contract.NotificationDestinationType
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT type, now() FROM olp.notification_destinations WHERE id=$1", *target.destinationID).Scan(&channel, &now); err != nil {
		return ruleSilence{}, err
	}
	if channel != contract.NotificationDestinationTypeWebhook {
		return ruleSilence{}, problem.Invalid("silence", "Only webhook destinations support silences.")
	}
	if !end.After(start) || !end.After(now) || start.Year() < 1 || end.Year() > 9999 {
		return ruleSilence{}, problem.Invalid("silence", "End must be after the start and in the future.")
	}
	return ruleSilence{start: &start, end: &end}, nil
}
