package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage/param"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/internal/usage/reports/exports"
)

type API struct {
	Access     *access.Server
	ExportJobs *exports.Store
	Artifacts  exports.ArtifactStore
}

func (s *API) Register(mux *http.ServeMux) {
	s.Access.Route(mux, "GET /api/v1/usage/summary", s.usageSummary)
	s.Access.Route(mux, "GET /api/v1/usage/breakdown", s.usageBreakdown)
	s.Access.Route(mux, "GET /api/v1/usage/unpriced-breakdown", s.unpricedBreakdown)
	s.Access.Route(mux, "GET /api/v1/usage/time-series", s.usageTimeSeries)
	s.Access.Route(mux, "GET /api/v1/usage/telemetry", s.usageTelemetry)
	s.Access.Route(mux, "GET /api/v1/usage/telemetry/breakdown", s.usageTelemetryBreakdown)
	s.Access.Route(mux, "GET /api/v1/usage/feedback", s.usageFeedback)
	s.Access.Route(mux, "GET /api/v1/usage/feedback/breakdown", s.usageFeedbackBreakdown)
	s.Access.Route(mux, "GET /api/v1/usage/guardrails", s.usageGuardrailAnalytics)
	s.Access.Route(mux, "GET /api/v1/usage/guardrails/breakdown", s.usageGuardrailAnalyticsBreakdown)
	s.Access.Route(mux, "GET /api/v1/usage/completeness", s.usageCompleteness)
	s.Access.Route(mux, "GET /api/v1/usage/comparison", s.usageComparison)
	s.Access.Route(mux, "GET /api/v1/usage/selector-savings", s.selectorSavings)
	s.Access.Route(mux, "GET /api/v1/usage/shadow-experiments", s.shadowExperiments)
	s.Access.Stream(mux, "GET /api/v1/requests/export.csv", s.exportRequestsCSV)
	s.Access.Stream(mux, "GET /api/v1/requests/export.jsonl", s.exportRequestsJSONL)
	s.Access.Route(mux, "GET /api/v1/requests/exports/field-restrictions", s.exportFieldRestrictions)
	s.Access.Route(mux, "POST /api/v1/requests/exports", s.createRequestExport)
	s.Access.Route(mux, "GET /api/v1/requests/exports", s.listRequestExports)
	s.Access.Route(mux, "GET /api/v1/requests/exports/{export_id}", s.getRequestExport)
	s.Access.Route(mux, "POST /api/v1/requests/exports/{export_id}/cancel", s.cancelRequestExport)
	s.Access.Route(mux, "DELETE /api/v1/requests/exports/{export_id}", s.deleteRequestExport)
	s.Access.Stream(mux, "GET /api/v1/requests/exports/{export_id}/download", s.downloadRequestExport, access.Deadline(2*time.Minute))
	s.Access.Stream(mux, "GET /api/v1/usage/export.csv", s.exportUsageCSV)
	s.Access.Route(mux, "GET /api/v1/requests", s.listRequests)
	s.Access.Route(mux, "GET /api/v1/requests/sessions", s.listRequestSessions)
	s.Access.Route(mux, "POST /api/v1/feedback", s.createFeedback)
	s.Access.Route(mux, "PATCH /api/v1/feedback/{feedback_id}", s.updateFeedback)
	s.Access.Route(mux, "PUT /api/v1/feedback/{feedback_id}", s.updateFeedback)
	s.Access.Route(mux, "DELETE /api/v1/feedback/{feedback_id}", s.deleteFeedback)
	s.Access.Route(mux, "GET /api/v1/requests/{request_id}", s.getRequest)
	s.Access.Route(mux, "GET /api/v1/requests/{request_id}/payload", s.getRequestPayload)
	s.Access.Route(mux, "POST /api/v1/requests/{request_id}/feedback", s.createRequestFeedback)
	s.Access.Route(mux, "GET /api/v1/traces", s.listTraces)
	s.Access.Route(mux, "GET /api/v1/traces/{trace_id}", s.getTrace)
	s.Access.Route(mux, "GET /api/v1/sessions/{session_id}/summary", s.getSessionSummary)
	s.Access.Route(mux, "GET /api/v1/saved-views", s.listSavedViews)
	s.Access.Route(mux, "POST /api/v1/saved-views", s.createSavedView)
	s.Access.Route(mux, "GET /api/v1/saved-views/{saved_view_id}", s.getSavedView)
	s.Access.Route(mux, "PATCH /api/v1/saved-views/{saved_view_id}", s.updateSavedView)
	s.Access.Route(mux, "DELETE /api/v1/saved-views/{saved_view_id}", s.deleteSavedView)
}

func (s *API) usageSummary(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	summary, err := reports.ReadSummary(r.Context(), s.Access.Pool, filters, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(summary), nil
}

func (s *API) usageCompleteness(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadCompleteness(r.Context(), s.Access.Pool, filters, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) usageBreakdown(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, dimension, limit, err := parseBreakdownQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadBreakdown(r.Context(), s.Access.Pool, filters, dimension, limit)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) usageTimeSeries(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, granularity, err := parseGranularityQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	series, err := reports.ReadSeries(r.Context(), s.Access.Pool, filters, granularity)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(series), nil
}

func (s *API) usageTelemetry(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, granularity, err := parseGranularityQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadTelemetry(r.Context(), s.Access.Pool, filters, granularity, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) usageTelemetryBreakdown(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, dimension, limit, err := parseBreakdownQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadTelemetryBreakdown(r.Context(), s.Access.Pool, filters, dimension, limit, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) usageFeedback(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, granularity, err := parseGranularityQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadFeedback(r.Context(), s.Access.Pool, filters, granularity, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) usageFeedbackBreakdown(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, dimension, limit, err := parseBreakdownQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadFeedbackBreakdown(r.Context(), s.Access.Pool, filters, dimension, limit, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func guardrailAnalyticsFilters(r *http.Request, p authz.Principal) (reports.GuardrailAnalyticsFilters, error) {
	base, err := usageFilters(r, p)
	if err != nil {
		return reports.GuardrailAnalyticsFilters{}, err
	}
	query := r.URL.Query()
	filters := reports.GuardrailAnalyticsFilters{
		Filters:     base,
		GuardrailID: param.Text(query, "guardrail_id"),
		Outcome:     param.Text(query, "outcome"),
		Phase:       param.Text(query, "phase"),
		Action:      param.Text(query, "action"),
	}
	if err = filters.Validate(); err != nil {
		return reports.GuardrailAnalyticsFilters{}, err
	}
	return filters, nil
}

func (s *API) usageGuardrailAnalytics(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := guardrailAnalyticsFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	raw := strings.TrimSpace(r.URL.Query().Get("granularity"))
	if raw == "" {
		raw = string(reports.GranularityHour)
	}
	granularity, err := reports.ParseGranularity(raw)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadGuardrailAnalytics(r.Context(), s.Access.Pool, filters, granularity, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) usageGuardrailAnalyticsBreakdown(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := guardrailAnalyticsFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	query := r.URL.Query()
	limit, err := param.Limit(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	dimension, err := reports.ParseGuardrailBreakdownDimension(query.Get("dimension"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadGuardrailAnalyticsBreakdown(r.Context(), s.Access.Pool, filters, dimension, limit, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func parseBreakdownQuery(r *http.Request, p authz.Principal) (reports.Filters, reports.Dimension, int, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return reports.Filters{}, "", 0, err
	}
	limit, err := param.Limit(r.URL.Query())
	if err != nil {
		return reports.Filters{}, "", 0, err
	}
	dimension, err := reports.ParseDimension(r.URL.Query().Get("dimension"), filters)
	if err != nil {
		return reports.Filters{}, "", 0, err
	}
	return filters, dimension, limit, nil
}

func parseGranularityQuery(r *http.Request, p authz.Principal) (reports.Filters, reports.Granularity, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return reports.Filters{}, "", err
	}
	raw := strings.TrimSpace(r.URL.Query().Get("granularity"))
	if raw == "" {
		raw = string(reports.GranularityHour)
	}
	granularity, err := reports.ParseGranularity(raw)
	if err != nil {
		return reports.Filters{}, "", err
	}
	return filters, granularity, nil
}

type commonReportFilters struct {
	route, model, operation          *string
	attributionKey, attributionValue *string
	attributions                     []reports.AttributionFilter
	attributionMatch                 string
	sessionID                        *string
	providerID, apiKey, projectID    *string
}

func parseCommonReportFilters(query url.Values, p authz.Principal) (commonReportFilters, error) {
	f := commonReportFilters{
		route:            param.Text(query, "route"),
		model:            param.Text(query, "model"),
		operation:        param.Text(query, "operation"),
		attributionKey:   param.Text(query, "attribution_key"),
		attributionValue: param.Text(query, "attribution_value"),
		sessionID:        param.Text(query, "session_id"),
	}
	var err error
	if f.providerID, err = param.UUID(query, "provider_id"); err != nil {
		return f, err
	}
	if f.apiKey, err = param.UUID(query, "api_key_id"); err != nil {
		return f, err
	}
	if f.projectID, err = param.UUID(query, "project_id"); err != nil {
		return f, err
	}
	if f.projectID != nil {
		if err = p.Project(f.projectID, authz.View); err != nil {
			return f, err
		}
	}
	if rawMatch := param.Text(query, "attribution_match"); rawMatch != nil {
		f.attributionMatch = strings.ToLower(*rawMatch)
	}
	if f.attributions, err = parseAttributionParams(query, f.attributionKey, f.attributionValue, f.sessionID); err != nil {
		return f, err
	}
	return f, nil
}

func parseAttributionParams(query url.Values, legacyKey, legacyValue, sessionID *string) ([]reports.AttributionFilter, error) {
	rawList := query["attribution"]
	var filters []reports.AttributionFilter
	for _, raw := range rawList {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key, val, hasVal := strings.Cut(trimmed, "=")
		key = strings.TrimSpace(key)
		var valuePtr *string
		if hasVal {
			v := strings.TrimSpace(val)
			valuePtr = &v
		}
		filters = append(filters, reports.AttributionFilter{Key: key, Value: valuePtr})
	}
	if legacyKey != nil {
		if !containsAttribution(filters, *legacyKey, legacyValue) {
			filters = append([]reports.AttributionFilter{{Key: *legacyKey, Value: legacyValue}}, filters...)
		}
	}
	if sessionID != nil {
		for _, attr := range filters {
			if attr.Key == "session" && attr.Value != nil && *attr.Value != *sessionID {
				return nil, problem.Fail(422, "invalid_filter", "session_id conflicts with the session attribution filter.")
			}
		}
	}
	return filters, nil
}

func containsAttribution(filters []reports.AttributionFilter, key string, value *string) bool {
	for _, f := range filters {
		if f.Key != key {
			continue
		}
		if f.Value == nil && value == nil {
			return true
		}
		if f.Value != nil && value != nil && *f.Value == *value {
			return true
		}
	}
	return false
}

func (s *API) requestFilters(r *http.Request, p authz.Principal) (reports.RequestFilters, error) {
	query := r.URL.Query()
	common, err := parseCommonReportFilters(query, p)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	filters := reports.RequestFilters{
		Route:            common.route,
		Model:            common.model,
		Operation:        common.operation,
		ErrorClass:       param.Text(query, "error_class"),
		Search:           param.Text(query, "search"),
		AttributionKey:   common.attributionKey,
		AttributionValue: common.attributionValue,
		Attributions:     common.attributions,
		AttributionMatch: common.attributionMatch,
		SessionID:        common.sessionID,
		ProviderID:       common.providerID,
		APIKey:           common.apiKey,
		ProjectID:        common.projectID,
		GuardrailID:      param.Text(query, "guardrail_id"),
		GuardrailOutcome: param.Text(query, "guardrail_outcome"),
		Projects:         visibleProjects(p),
	}
	if filters.Search != nil {
		if err = p.Authorize(authz.ReadPayloads); err != nil {
			return filters, err
		}
	}
	if filters.StatusCode, err = param.Status(query); err != nil {
		return filters, err
	}
	if filters.StatusClass, err = param.StatusClass(query); err != nil {
		return filters, err
	}
	if filters.CacheResult, err = param.CacheResult(query); err != nil {
		return filters, err
	}
	if filters.TraceID, err = param.TraceID(query); err != nil {
		return filters, err
	}
	if filters.RequestID, err = param.UUID(query, "request_id"); err != nil {
		return filters, err
	}
	if filters.StartedAfter, err = param.Time(query, "started_after"); err != nil {
		return filters, err
	}
	if filters.StartedBefore, err = param.Time(query, "started_before"); err != nil {
		return filters, err
	}
	if filters.HasFeedback, err = param.Bool(query, "has_feedback"); err != nil {
		return filters, err
	}
	if filters.FeedbackMin, err = param.FloatRange(query, "feedback_min", reports.FeedbackMinValue, reports.FeedbackMaxValue); err != nil {
		return filters, err
	}
	if filters.FeedbackMax, err = param.FloatRange(query, "feedback_max", reports.FeedbackMinValue, reports.FeedbackMaxValue); err != nil {
		return filters, err
	}
	if filters.HasPayload, err = param.Bool(query, "has_payload"); err != nil {
		return filters, err
	}
	return filters, filters.Validate()
}

func (s *API) listRequests(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := s.requestFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	query := r.URL.Query()
	cursor, err := param.Cursor(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	limit, err := param.Limit(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, next, err := reports.ListRequests(r.Context(), s.Access.Pool, filters, cursor, limit)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(param.Page[reports.RequestListItem]{Items: items, NextCursor: next}), nil
}

func (s *API) getRequest(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "request_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	detail, err := reports.GetRequest(r.Context(), s.Access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err = authorizeRequestProject(r.Context(), s.Access.Pool, p, detail.APIKeyID, "The request does not exist."); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(detail), nil
}

func (s *API) getRequestPayload(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "request_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.Access.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	target, err := reports.LookupRequestByID(ctx, tx, id)
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The request payload is not available.")
	}
	keyProject, err := authorizeRequestProject(ctx, tx, p, target.APIKeyID, "The request payload is not available.")
	if err != nil {
		return httpkit.Reply{}, err
	}
	payload, err := reports.ReadRequestPayload(ctx, tx, id)
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The request payload is not available.")
	}
	if err = access.AuditBatch(ctx, tx, r, p.Actor(), []access.AuditItem{{
		Action:    "request.payload.read",
		Resource:  "request",
		ID:        id,
		Outcome:   "success",
		ProjectID: keyProject,
	}}); err != nil {
		return httpkit.Reply{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(payload), nil
}

type feedbackFields struct {
	Value    *float64        `json:"value"`
	Weight   *float64        `json:"weight"`
	Source   *string         `json:"source"`
	Metadata json.RawMessage `json:"metadata"`
}

func (f feedbackFields) validate() (reports.ValidatedFeedback, error) {
	return reports.CreateFeedbackInput{
		Value:    f.Value,
		Weight:   f.Weight,
		Source:   f.Source,
		Metadata: f.Metadata,
	}.Validate()
}

type createFeedbackBody struct {
	RequestID *string `json:"request_id"`
	TraceID   *string `json:"trace_id"`
	feedbackFields
}

func mapRequestNotFound(err error, msg string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.Fail(http.StatusNotFound, "not_found", msg)
	}
	return err
}

func authorizeRequestProject(ctx context.Context, q database.Queryer, p authz.Principal, apiKeyID *string, notFoundMsg string) (*string, error) {
	// A keyless request is the installation's own and belongs to no project.
	var keyProject *string
	if apiKeyID != nil {
		var err error
		if keyProject, err = reports.ReadKeyProject(ctx, q, *apiKeyID); err != nil {
			return nil, err
		}
	}
	if p.Project(keyProject, authz.View) != nil {
		return nil, problem.Fail(http.StatusNotFound, "not_found", notFoundMsg)
	}
	return keyProject, nil
}

// authorizeFeedbackMutation lets a caller change their own entry; anyone else's
// takes a project manager.
func authorizeFeedbackMutation(p authz.Principal, entry reports.FeedbackEntry, keyProject *string) error {
	if userID := p.UserID(); userID != "" && entry.CreatedBy != nil && *entry.CreatedBy == userID {
		return nil
	}
	return p.Project(keyProject, authz.Change)
}

func (s *API) createFeedback(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var body createFeedbackBody
	if err := httpkit.Decode(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	validated, err := body.validate()
	if err != nil {
		return httpkit.Reply{}, err
	}
	hasRequestID := body.RequestID != nil && strings.TrimSpace(*body.RequestID) != ""
	hasTraceID := body.TraceID != nil && strings.TrimSpace(*body.TraceID) != ""
	if !hasRequestID && !hasTraceID {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_feedback", "Provide request_id or trace_id.")
	}
	var parsedReqID string
	if hasRequestID {
		parsedReqID, err = ids.Parse(strings.TrimSpace(*body.RequestID))
		if err != nil {
			return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_feedback", "Use a valid UUID for request_id.")
		}
	}
	var parsedTraceID []byte
	if hasTraceID {
		parsedTraceID, err = param.ParseTraceID(*body.TraceID)
		if err != nil {
			return httpkit.Reply{}, err
		}
	}
	var target reports.FeedbackTarget
	if hasRequestID {
		target, err = reports.LookupRequestByID(r.Context(), s.Access.Pool, parsedReqID)
	} else {
		target, err = reports.LookupRequestByTraceID(r.Context(), s.Access.Pool, parsedTraceID, visibleProjects(p))
	}
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The request does not exist.")
	}
	return s.persistFeedback(r, p, target, validated, parsedTraceID)
}

func (s *API) createRequestFeedback(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "request_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var body feedbackFields
	if err := httpkit.Decode(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	validated, err := body.validate()
	if err != nil {
		return httpkit.Reply{}, err
	}
	target, err := reports.LookupRequestByID(r.Context(), s.Access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The request does not exist.")
	}
	return s.persistFeedback(r, p, target, validated, nil)
}

func (s *API) persistFeedback(r *http.Request, p authz.Principal, target reports.FeedbackTarget, validated reports.ValidatedFeedback, expectedTraceID []byte) (httpkit.Reply, error) {
	if _, err := authorizeRequestProject(r.Context(), s.Access.Pool, p, target.APIKeyID, "The request does not exist."); err != nil {
		return httpkit.Reply{}, err
	}
	if expectedTraceID != nil && !bytes.Equal(target.TraceID, expectedTraceID) {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_feedback", "request_id and trace_id do not refer to the same request.")
	}
	var createdBy *string
	if userID := p.UserID(); userID != "" {
		createdBy = &userID
	}
	entry, err := reports.InsertFeedback(r.Context(), s.Access.Pool, target, validated, createdBy)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusCreated, Body: entry}, nil
}

func (s *API) updateFeedback(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "feedback_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var body feedbackFields
	if err := httpkit.Decode(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	input := reports.UpdateFeedbackInput{
		Value:    body.Value,
		Weight:   body.Weight,
		Source:   body.Source,
		Metadata: body.Metadata,
	}
	if !input.HasAnyField() {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_feedback", "Provide at least one feedback field to update.")
	}
	ctx := r.Context()
	tx, err := s.Access.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	record, err := reports.LookupFeedbackByID(ctx, tx, id)
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The feedback entry does not exist.")
	}
	keyProject, err := authorizeRequestProject(ctx, tx, p, record.APIKeyID, "The feedback entry does not exist.")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = authorizeFeedbackMutation(p, record.Entry, keyProject); err != nil {
		return httpkit.Reply{}, err
	}
	validated, err := input.Validate(record.Entry)
	if err != nil {
		return httpkit.Reply{}, err
	}
	updated, err := reports.UpdateFeedback(ctx, tx, id, validated)
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The feedback entry does not exist.")
	}
	if err = access.AuditBatch(ctx, tx, r, p.Actor(), []access.AuditItem{{
		Action:    "request.feedback.update",
		Resource:  "request_feedback",
		ID:        id,
		Outcome:   "success",
		ProjectID: keyProject,
		Before:    record.Entry,
		After:     updated,
	}}); err != nil {
		return httpkit.Reply{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(updated), nil
}

func (s *API) deleteFeedback(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "feedback_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.Access.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	record, err := reports.LookupFeedbackByID(ctx, tx, id)
	if err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The feedback entry does not exist.")
	}
	keyProject, err := authorizeRequestProject(ctx, tx, p, record.APIKeyID, "The feedback entry does not exist.")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = authorizeFeedbackMutation(p, record.Entry, keyProject); err != nil {
		return httpkit.Reply{}, err
	}
	if err = reports.DeleteFeedback(ctx, tx, id); err != nil {
		return httpkit.Reply{}, mapRequestNotFound(err, "The feedback entry does not exist.")
	}
	if err = access.AuditBatch(ctx, tx, r, p.Actor(), []access.AuditItem{{
		Action:    "request.feedback.delete",
		Resource:  "request_feedback",
		ID:        id,
		Outcome:   "success",
		ProjectID: keyProject,
		Before:    record.Entry,
	}}); err != nil {
		return httpkit.Reply{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, nil
}

func (s *API) listTraces(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := s.requestFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	query := r.URL.Query()
	cursor, err := param.TraceCursor(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	limit, err := param.Limit(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, next, err := reports.ListTraces(r.Context(), s.Access.Pool, filters, cursor, limit, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(param.Page[reports.TraceListItem]{Items: items, NextCursor: next}), nil
}

func (s *API) listRequestSessions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := s.requestFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	query := r.URL.Query()
	cursor, err := param.StringCursor(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	limit, err := param.Limit(query)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, next, err := reports.ListSessions(r.Context(), s.Access.Pool, filters, cursor, limit, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(param.Page[reports.SessionSummary]{Items: items, NextCursor: next}), nil
}

func (s *API) getTrace(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	traceID, err := param.ParseTraceID(r.PathValue("trace_id"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	projectID, err := param.UUID(r.URL.Query(), "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if projectID != nil {
		if err = p.Project(projectID, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
	}
	trace, err := reports.ReadTrace(r.Context(), s.Access.Pool, traceID, reports.TraceQueryOptions{
		Projects:  visibleProjects(p),
		ProjectID: projectID,
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(trace), nil
}

func (s *API) getSessionSummary(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	sessionID := r.PathValue("session_id")
	filters, err := s.requestFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	summary, err := reports.ReadSessionSummary(r.Context(), s.Access.Pool, sessionID, filters)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(summary), nil
}

func visibleProjects(p authz.Principal) reports.ProjectScope {
	if p.AllProjects {
		return reports.AllProjects()
	}
	return reports.OnlyProjects(p.ProjectIDs()...)
}

func usageFilters(r *http.Request, p authz.Principal) (reports.Filters, error) {
	query := r.URL.Query()
	start, err := param.RequiredTime(query, "start")
	if err != nil {
		return reports.Filters{}, err
	}
	end, err := param.RequiredTime(query, "end")
	if err != nil {
		return reports.Filters{}, err
	}
	common, err := parseCommonReportFilters(query, p)
	if err != nil {
		return reports.Filters{}, err
	}
	projects := visibleProjects(p)
	if common.projectID != nil {
		projects = reports.OnlyProjects(*common.projectID)
	}
	filters := reports.Filters{
		Start:            start,
		End:              end,
		Route:            common.route,
		Model:            common.model,
		Operation:        common.operation,
		AttributionKey:   common.attributionKey,
		AttributionValue: common.attributionValue,
		Attributions:     common.attributions,
		AttributionMatch: common.attributionMatch,
		SessionID:        common.sessionID,
		ProviderID:       common.providerID,
		APIKey:           common.apiKey,
		Projects:         projects,
	}
	if err = filters.Validate(); err != nil {
		return reports.Filters{}, err
	}
	return filters, nil
}

func (s *API) usageComparison(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	query := r.URL.Query()
	if len(query["project_id"]) != 1 || param.Text(query, "project_id") == nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Select one project to compare its usage.")
	}
	filters, err := usageFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	now := time.Now()
	previous, err := reports.ComparisonBaseline(filters, now)
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.Access.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	report, err := reports.ReadComparison(ctx, tx, previous, filters, now)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) selectorSavings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadSelectorSavings(r.Context(), s.Access.Pool, filters)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) shadowExperiments(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadExperiments(r.Context(), s.Access.Pool, filters)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func (s *API) unpricedBreakdown(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := usageFilters(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	limit, err := param.Limit(r.URL.Query())
	if err != nil {
		return httpkit.Reply{}, err
	}
	report, err := reports.ReadUnpricedBreakdown(r.Context(), s.Access.Pool, filters, limit)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}
