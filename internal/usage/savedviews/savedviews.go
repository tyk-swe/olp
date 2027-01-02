package savedviews

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

type Scope string

const (
	ScopeUsage   Scope = "usage"
	ScopeHistory Scope = "history"
)

type Visibility string

const (
	VisibilityPersonal     Visibility = "personal"
	VisibilityProject      Visibility = "project"
	VisibilityInstallation Visibility = "installation"
)

const MaxNameLength = 60

// AttributionTag is one persisted attribution filter predicate inside a saved view.
type AttributionTag struct {
	Key   string  `json:"key"`
	Value *string `json:"value,omitempty"`
}

// Filters is the allowlist of validated filter fields persisted with a saved
// view. Decoding drops members it does not declare, so they are never stored.
type Filters struct {
	Route            *string          `json:"route,omitempty"`
	ProviderID       *string          `json:"provider_id,omitempty"`
	Model            *string          `json:"model,omitempty"`
	APIKeyID         *string          `json:"api_key_id,omitempty"`
	ProjectID        *string          `json:"project_id,omitempty"`
	SessionID        *string          `json:"session_id,omitempty"`
	Operation        *string          `json:"operation,omitempty"`
	AttributionKey   *string          `json:"attribution_key,omitempty"`
	AttributionValue *string          `json:"attribution_value,omitempty"`
	Attributions     []AttributionTag `json:"attributions,omitempty"`
	AttributionMatch *string          `json:"attribution_match,omitempty"`

	// Usage-only fields
	Start       *string `json:"start,omitempty"`
	End         *string `json:"end,omitempty"`
	Dimension   *string `json:"dimension,omitempty"`
	Granularity *string `json:"granularity,omitempty"`
	Metric      *string `json:"metric,omitempty"`

	// History-only fields
	HasFeedback   *bool    `json:"has_feedback,omitempty"`
	FeedbackMin   *float64 `json:"feedback_min,omitempty"`
	FeedbackMax   *float64 `json:"feedback_max,omitempty"`
	StatusCode    *int     `json:"status_code,omitempty"`
	StatusClass   *string  `json:"status_class,omitempty"`
	CacheResult   *string  `json:"cache_result,omitempty"`
	ErrorClass    *string  `json:"error_class,omitempty"`
	StartedAfter  *string  `json:"started_after,omitempty"`
	StartedBefore *string  `json:"started_before,omitempty"`
	TraceID       *string  `json:"trace_id,omitempty"`
	RequestID     *string  `json:"request_id,omitempty"`
	View          *string  `json:"view,omitempty"`

	Search           *string `json:"search,omitempty"`
	HasPayload       *bool   `json:"has_payload,omitempty"`
	GuardrailID      *string `json:"guardrail_id,omitempty"`
	GuardrailOutcome *string `json:"guardrail_outcome,omitempty"`
}

type SavedView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Scope       Scope      `json:"scope"`
	Visibility  Visibility `json:"visibility"`
	ProjectID   *string    `json:"project_id"`
	OwnerUserID string     `json:"owner_user_id"`
	Filters     Filters    `json:"filters"`
	CanEdit     bool       `json:"can_edit"`
	ETag        string     `json:"etag"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type ListQuery struct {
	Scope       *Scope
	Visibility  *Visibility
	ProjectID   *string
	OwnerUserID string
	AllProjects bool
	ProjectIDs  []string
}

type CreateParams struct {
	Name        string
	Scope       Scope
	Visibility  Visibility
	ProjectID   *string
	OwnerUserID string
	Filters     Filters
}

type UpdateParams struct {
	ETag       string
	ID         string
	Name       string
	Visibility Visibility
	ProjectID  *string
	Filters    Filters
}

func ParseScope(raw string) (Scope, error) {
	switch s := Scope(strings.TrimSpace(raw)); s {
	case ScopeUsage, ScopeHistory:
		return s, nil
	default:
		return "", problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a scope of usage or history.")
	}
}

func ParseVisibility(raw string) (Visibility, error) {
	switch v := Visibility(strings.TrimSpace(raw)); v {
	case VisibilityPersonal, VisibilityProject, VisibilityInstallation:
		return v, nil
	default:
		return "", problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a visibility of personal, project, or installation.")
	}
}

func ValidateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > MaxNameLength {
		return "", problem.Fail(http.StatusBadRequest, "invalid_name", "Use a saved view name between 1 and 60 characters.")
	}
	return name, nil
}

func ValidateVisibilityScope(vis Visibility, projectID *string) (*string, error) {
	switch vis {
	case VisibilityProject:
		if projectID == nil || strings.TrimSpace(*projectID) == "" {
			return nil, problem.Fail(http.StatusBadRequest, "invalid_filter", "Project saved views require a project_id.")
		}
		parsed, err := ids.Parse(strings.TrimSpace(*projectID))
		if err != nil {
			return nil, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a valid identifier for project_id.")
		}
		return &parsed, nil
	case VisibilityPersonal, VisibilityInstallation:
		if projectID != nil && strings.TrimSpace(*projectID) != "" {
			return nil, problem.Fail(http.StatusBadRequest, "invalid_filter", "Only project saved views may specify a project_id.")
		}
		return nil, nil
	default:
		return nil, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a visibility of personal, project, or installation.")
	}
}

func trimOptional(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		return nil
	}
	return &v
}

// NormalizeAndValidate trims fields, verifies scope compatibility, and checks
// every identifier, timestamp, enum, and attribution predicate.
func (f Filters) NormalizeAndValidate(scope Scope) (Filters, error) {
	out := Filters{
		Route:            trimOptional(f.Route),
		ProviderID:       trimOptional(f.ProviderID),
		Model:            trimOptional(f.Model),
		APIKeyID:         trimOptional(f.APIKeyID),
		ProjectID:        trimOptional(f.ProjectID),
		SessionID:        trimOptional(f.SessionID),
		Operation:        trimOptional(f.Operation),
		AttributionKey:   trimOptional(f.AttributionKey),
		AttributionValue: trimOptional(f.AttributionValue),
		AttributionMatch: trimOptional(f.AttributionMatch),
		Start:            trimOptional(f.Start),
		End:              trimOptional(f.End),
		Dimension:        trimOptional(f.Dimension),
		Granularity:      trimOptional(f.Granularity),
		Metric:           trimOptional(f.Metric),
		HasFeedback:      f.HasFeedback,
		FeedbackMin:      f.FeedbackMin,
		FeedbackMax:      f.FeedbackMax,
		StatusCode:       f.StatusCode,
		StatusClass:      trimOptional(f.StatusClass),
		CacheResult:      trimOptional(f.CacheResult),
		ErrorClass:       trimOptional(f.ErrorClass),
		StartedAfter:     trimOptional(f.StartedAfter),
		StartedBefore:    trimOptional(f.StartedBefore),
		TraceID:          trimOptional(f.TraceID),
		RequestID:        trimOptional(f.RequestID),
		View:             trimOptional(f.View),
		Search:           trimOptional(f.Search),
		HasPayload:       f.HasPayload,
		GuardrailID:      trimOptional(f.GuardrailID),
		GuardrailOutcome: trimOptional(f.GuardrailOutcome),
	}

	if scope == ScopeUsage {
		if out.StatusCode != nil || out.StatusClass != nil || out.CacheResult != nil ||
			out.ErrorClass != nil || out.StartedAfter != nil || out.StartedBefore != nil ||
			out.TraceID != nil || out.RequestID != nil || out.View != nil || out.HasFeedback != nil || out.FeedbackMin != nil || out.FeedbackMax != nil ||
			out.Search != nil || out.HasPayload != nil || out.GuardrailID != nil || out.GuardrailOutcome != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Usage saved views cannot include request history filter fields.")
		}
		if out.Metric != nil {
			switch *out.Metric {
			case "requests", "cost", "tokens", "latency", "error_rate", "feedback":
			default:
				return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The usage chart metric is invalid.")
			}
		}
	} else {
		if out.GuardrailOutcome != nil {
			outcome := strings.ToLower(*out.GuardrailOutcome)
			out.GuardrailOutcome = &outcome
		}
		history := reports.RequestFilters{
			HasFeedback: out.HasFeedback, FeedbackMin: out.FeedbackMin, FeedbackMax: out.FeedbackMax,
			GuardrailID: out.GuardrailID, GuardrailOutcome: out.GuardrailOutcome,
		}
		if err := history.Validate(); err != nil {
			return Filters{}, err
		}
		if out.Metric != nil || out.Start != nil || out.End != nil || out.Dimension != nil || out.Granularity != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "History saved views cannot include usage report filter fields.")
		}
		if out.View != nil {
			v := strings.ToLower(*out.View)
			switch v {
			case "requests", "traces", "sessions":
				out.View = &v
			default:
				return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a view of requests, traces, or sessions.")
			}
		}
	}

	for _, pair := range []struct {
		name string
		ptr  **string
	}{
		{"provider_id", &out.ProviderID},
		{"api_key_id", &out.APIKeyID},
		{"project_id", &out.ProjectID},
		{"request_id", &out.RequestID},
	} {
		if *pair.ptr != nil {
			parsed, err := ids.Parse(**pair.ptr)
			if err != nil {
				return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a valid identifier for "+pair.name+".")
			}
			*pair.ptr = &parsed
		}
	}

	if out.Operation != nil && !usage.ValidOperation(*out.Operation) {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_operation", "The operation filter is invalid.")
	}
	if out.AttributionValue != nil && out.AttributionKey == nil {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution_value filter requires attribution_key.")
	}
	if out.AttributionKey != nil && !attribution.ValidKey(*out.AttributionKey) {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution_key filter is invalid.")
	}
	if out.AttributionValue != nil && !attribution.ValidValue(*out.AttributionValue) {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution_value filter is invalid.")
	}
	if out.SessionID != nil && !attribution.ValidValue(*out.SessionID) {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The session_id filter is invalid.")
	}
	if out.AttributionMatch != nil {
		m := strings.ToLower(*out.AttributionMatch)
		if m != reports.AttributionMatchAll && m != reports.AttributionMatchAny {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use an attribution_match of all or any.")
		}
		out.AttributionMatch = &m
	}
	if len(f.Attributions) > reports.MaxAttributionFilters {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use at most 8 attribution filters per saved view.")
	}
	if len(f.Attributions) > 0 {
		out.Attributions = make([]AttributionTag, 0, len(f.Attributions))
		for _, tag := range f.Attributions {
			key := strings.TrimSpace(tag.Key)
			if !attribution.ValidKey(key) {
				return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution filter key is invalid.")
			}
			var valPtr *string
			if tag.Value != nil {
				v := strings.TrimSpace(*tag.Value)
				if !attribution.ValidValue(v) {
					return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution filter value is invalid.")
				}
				valPtr = &v
			}
			if out.SessionID != nil && key == "session" && valPtr != nil && *valPtr != *out.SessionID {
				return Filters{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_filter", "session_id conflicts with the session attribution filter.")
			}
			out.Attributions = append(out.Attributions, AttributionTag{Key: key, Value: valPtr})
		}
	}

	if out.Start != nil {
		if _, err := time.Parse(time.RFC3339, *out.Start); err != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_range", "Use an RFC 3339 timestamp for start.")
		}
	}
	if out.End != nil {
		if _, err := time.Parse(time.RFC3339, *out.End); err != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_range", "Use an RFC 3339 timestamp for end.")
		}
	}
	if out.Dimension != nil {
		validDim := false
		for _, d := range []reports.Dimension{
			reports.DimensionRoute, reports.DimensionProvider, reports.DimensionModel,
			reports.DimensionModelFamily, reports.DimensionEstimateProvenance,
			reports.DimensionAPIKey, reports.DimensionEndUser, reports.DimensionProject,
			reports.DimensionSession, reports.DimensionOperation, reports.DimensionAttribution,
		} {
			if *out.Dimension == string(d) {
				validDim = true
				break
			}
		}
		if !validDim {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_dimension", "The dimension filter is invalid.")
		}
	}
	if out.Granularity != nil {
		if _, err := reports.ParseGranularity(*out.Granularity); err != nil {
			return Filters{}, err
		}
	}
	if out.StatusCode != nil && (*out.StatusCode < 100 || *out.StatusCode > 599) {
		return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use an HTTP status code from 100 to 599.")
	}
	if out.StatusClass != nil {
		sc := strings.ToLower(*out.StatusClass)
		switch sc {
		case "errors", "2xx", "4xx", "5xx":
			out.StatusClass = &sc
		default:
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a status_class of errors, 2xx, 4xx, or 5xx.")
		}
		if out.StatusCode != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use either status_code or status_class, not both.")
		}
	}
	if out.CacheResult != nil {
		cr := strings.ToLower(*out.CacheResult)
		switch cr {
		case "hit", "semantic-hit", "miss", "bypass", "any_hit":
			out.CacheResult = &cr
		default:
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a cache_result of hit, semantic-hit, miss, bypass, or any_hit.")
		}
	}
	if out.StartedAfter != nil {
		if _, err := time.Parse(time.RFC3339, *out.StartedAfter); err != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_range", "Use an RFC 3339 timestamp for started_after.")
		}
	}
	if out.StartedBefore != nil {
		if _, err := time.Parse(time.RFC3339, *out.StartedBefore); err != nil {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_range", "Use an RFC 3339 timestamp for started_before.")
		}
	}
	if out.TraceID != nil {
		trimmed := strings.ToLower(*out.TraceID)
		decoded, err := hex.DecodeString(trimmed)
		if len(trimmed) != 32 || err != nil || len(decoded) != 16 {
			return Filters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a 32-character hexadecimal trace_id.")
		}
		out.TraceID = &trimmed
	}
	// The request list bounds what payload search combines with, so a view that
	// searches is checked as the whole query it will send.
	if out.Search != nil {
		if err := out.searchQuery().Validate(); err != nil {
			return Filters{}, err
		}
	}

	return out, nil
}

// searchQuery is the request list query of a view whose fields have already
// passed NormalizeAndValidate.
func (f Filters) searchQuery() reports.RequestFilters {
	at := func(raw *string) *time.Time {
		if raw == nil {
			return nil
		}
		parsed, _ := time.Parse(time.RFC3339, *raw)
		return &parsed
	}
	query := reports.RequestFilters{
		Search: f.Search, HasPayload: f.HasPayload,
		Route: f.Route, ProviderID: f.ProviderID, Model: f.Model, APIKey: f.APIKeyID, ProjectID: f.ProjectID,
		SessionID: f.SessionID, RequestID: f.RequestID, Operation: f.Operation, ErrorClass: f.ErrorClass,
		StatusCode: f.StatusCode, StatusClass: f.StatusClass, CacheResult: f.CacheResult,
		HasFeedback: f.HasFeedback, FeedbackMin: f.FeedbackMin, FeedbackMax: f.FeedbackMax,
		GuardrailID: f.GuardrailID, GuardrailOutcome: f.GuardrailOutcome,
		StartedAfter: at(f.StartedAfter), StartedBefore: at(f.StartedBefore),
	}
	if f.TraceID != nil {
		query.TraceID, _ = hex.DecodeString(*f.TraceID)
	}
	return query
}

const selectColumns = `id::text, name, scope, visibility, project_id::text, owner_user_id::text, filters, etag::text, created_at, updated_at`

func scanView(row interface{ Scan(...any) error }) (SavedView, error) {
	var v SavedView
	var rawFilters []byte
	err := row.Scan(
		&v.ID, &v.Name, &v.Scope, &v.Visibility,
		&v.ProjectID, &v.OwnerUserID, &rawFilters,
		&v.ETag, &v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return SavedView{}, err
	}
	if len(rawFilters) > 0 {
		if err := json.Unmarshal(rawFilters, &v.Filters); err != nil {
			return SavedView{}, fmt.Errorf("decode saved view filters: %w", err)
		}
	}
	v.CreatedAt = v.CreatedAt.UTC()
	v.UpdatedAt = v.UpdatedAt.UTC()
	return v, nil
}

func List(ctx context.Context, q database.Queryer, lq ListQuery) ([]SavedView, error) {
	var sql strings.Builder
	var args []any
	bind := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	sql.WriteString("SELECT " + selectColumns + " FROM olp.saved_views WHERE (")
	sql.WriteString("(visibility = 'personal' AND owner_user_id = " + bind(lq.OwnerUserID) + "::uuid)")
	if lq.AllProjects {
		sql.WriteString(" OR visibility IN ('project', 'installation')")
	} else if len(lq.ProjectIDs) > 0 {
		sql.WriteString(" OR (visibility = 'project' AND project_id = ANY(" + bind(lq.ProjectIDs) + "::uuid[]))")
	}
	sql.WriteString(")")

	if lq.Scope != nil {
		sql.WriteString(" AND scope = " + bind(string(*lq.Scope)))
	}
	if lq.Visibility != nil {
		sql.WriteString(" AND visibility = " + bind(string(*lq.Visibility)))
	}
	if lq.ProjectID != nil {
		sql.WriteString(" AND project_id = " + bind(*lq.ProjectID) + "::uuid")
	}
	sql.WriteString(" ORDER BY visibility ASC, lower(name) ASC, id ASC")

	rows, err := q.Query(ctx, sql.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list saved views: %w", err)
	}
	defer rows.Close()

	items := []SavedView{}
	for rows.Next() {
		v, err := scanView(rows)
		if err != nil {
			return nil, fmt.Errorf("list saved views: %w", err)
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func Get(ctx context.Context, q database.Queryer, id string) (SavedView, error) {
	return scanView(q.QueryRow(ctx, "SELECT "+selectColumns+" FROM olp.saved_views WHERE id = $1::uuid", id))
}

func Create(ctx context.Context, q database.Queryer, p CreateParams) (SavedView, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return SavedView{}, err
	}
	etag, err := uuid.NewV7()
	if err != nil {
		return SavedView{}, err
	}
	encoded, err := json.Marshal(p.Filters)
	if err != nil {
		return SavedView{}, err
	}
	return scanView(q.QueryRow(ctx,
		`INSERT INTO olp.saved_views (id, name, scope, visibility, project_id, owner_user_id, filters, etag)
		 VALUES ($1::uuid, $2, $3, $4, $5::uuid, $6::uuid, $7::jsonb, $8::uuid)
		 RETURNING `+selectColumns,
		id.String(), p.Name, string(p.Scope), string(p.Visibility), p.ProjectID, p.OwnerUserID, encoded, etag.String(),
	))
}

func Update(ctx context.Context, q database.Queryer, p UpdateParams) (SavedView, error) {
	etag, err := uuid.NewV7()
	if err != nil {
		return SavedView{}, err
	}
	encoded, err := json.Marshal(p.Filters)
	if err != nil {
		return SavedView{}, err
	}
	updated, err := scanView(q.QueryRow(ctx,
		`UPDATE olp.saved_views
		 SET name = $2, visibility = $3, project_id = $4::uuid, filters = $5::jsonb, etag = $6::uuid, updated_at = now()
		 WHERE id = $1::uuid AND etag = $7::uuid
		 RETURNING `+selectColumns,
		p.ID, p.Name, string(p.Visibility), p.ProjectID, encoded, etag.String(), p.ETag,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedView{}, staleView()
	}
	return updated, err
}

func Delete(ctx context.Context, q database.Execer, id, etag string) error {
	tag, err := q.Exec(ctx, "DELETE FROM olp.saved_views WHERE id = $1::uuid AND etag = $2::uuid", id, etag)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return staleView()
	}
	return nil
}

func staleView() error {
	return problem.Fail(http.StatusPreconditionFailed, "etag_mismatch", "This saved view changed. Reload it and try again.")
}
