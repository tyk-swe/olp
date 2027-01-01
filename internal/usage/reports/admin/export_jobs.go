package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage/param"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/internal/usage/reports/exports"
)

type exportFieldRestrictionsResponse struct {
	DeniedFields    []string            `json:"denied_fields"`
	CanReadPayloads bool                `json:"can_read_payloads"`
	PayloadFields   []string            `json:"payload_fields"`
	Formats         map[string][]string `json:"formats"`
}

type createRequestExportFilters struct {
	Route            *string                             `json:"route"`
	ProviderID       *string                             `json:"provider_id"`
	Model            *string                             `json:"model"`
	APIKeyID         *string                             `json:"api_key_id"`
	Operation        *string                             `json:"operation"`
	StatusCode       *int                                `json:"status_code"`
	StatusClass      *string                             `json:"status_class"`
	CacheResult      *string                             `json:"cache_result"`
	TraceID          *string                             `json:"trace_id"`
	RequestID        *string                             `json:"request_id"`
	ErrorClass       *string                             `json:"error_class"`
	AttributionKey   *string                             `json:"attribution_key"`
	AttributionValue *string                             `json:"attribution_value"`
	Attributions     []exports.AttributionFilterSnapshot `json:"attributions"`
	AttributionMatch *string                             `json:"attribution_match"`
	SessionID        *string                             `json:"session_id"`
	StartedAfter     *string                             `json:"started_after"`
	StartedBefore    *string                             `json:"started_before"`
	HasFeedback      *bool                               `json:"has_feedback"`
	FeedbackMin      *float64                            `json:"feedback_min"`
	FeedbackMax      *float64                            `json:"feedback_max"`
	Search           *string                             `json:"search"`
	HasPayload       *bool                               `json:"has_payload"`
	GuardrailID      *string                             `json:"guardrail_id"`
	GuardrailOutcome *string                             `json:"guardrail_outcome"`
	ProjectID        *string                             `json:"project_id"`
}

type createRequestExportRequest struct {
	Format      string                     `json:"format"`
	JSONLFormat string                     `json:"jsonl_format"`
	Fields      []string                   `json:"fields"`
	MaxRows     *int                       `json:"max_rows"`
	Filters     createRequestExportFilters `json:"filters"`
}

type requestExportListResponse struct {
	Items []exports.Job `json:"items"`
}

func (s *API) exportJobsStore() *exports.Store {
	if s.ExportJobs != nil {
		return s.ExportJobs
	}
	return exports.NewStore(s.Access.Pool)
}

func (s *API) exportFieldRestrictions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	denied, err := reports.LoadDeniedFields(r.Context(), s.Access.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}
	payloadFields := make([]string, len(reports.PayloadExportFields))
	copy(payloadFields, reports.PayloadExportFields)
	return httpkit.OK(exportFieldRestrictionsResponse{
		DeniedFields:    denied,
		CanReadPayloads: includeJSONLPayloads(p),
		PayloadFields:   payloadFields,
		Formats: map[string][]string{
			"csv":             reports.FormatFields(reports.ExportFormatCSV, ""),
			"eval_record":     reports.FormatFields(reports.ExportFormatJSONL, reports.JSONLFormatEvalRecord),
			"openai_messages": reports.FormatFields(reports.ExportFormatJSONL, reports.JSONLFormatOpenAIMessages),
		},
	}), nil
}

func (s *API) createRequestExport(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var body createRequestExportRequest
	if err := httpkit.Decode(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	format, err := reports.ParseExportFormat(body.Format)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var jsonlFormatPtr *reports.JSONLFormat
	var jsonlFormat reports.JSONLFormat
	if format == reports.ExportFormatJSONL {
		jsonlFormat, err = reports.ParseJSONLFormat(body.JSONLFormat)
		if err != nil {
			return httpkit.Reply{}, err
		}
		jsonlFormatPtr = &jsonlFormat
	} else if strings.TrimSpace(body.JSONLFormat) != "" {
		return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "jsonl_format is only valid when format is jsonl.")
	}

	maxRows := exports.MaxExportRows
	if body.MaxRows != nil {
		if *body.MaxRows < 1 || *body.MaxRows > exports.MaxExportRows {
			return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_filter", fmt.Sprintf("max_rows must be between 1 and %d.", exports.MaxExportRows))
		}
		maxRows = *body.MaxRows
	}

	filters, err := parseExportBodyFilters(body.Filters, p)
	if err != nil {
		return httpkit.Reply{}, err
	}

	denied, err := reports.LoadDeniedFields(r.Context(), s.Access.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}
	canReadPayloads := includeJSONLPayloads(p)
	effectiveFields, err := reports.ResolveExportFields(format, jsonlFormat, body.Fields, denied, canReadPayloads)
	if err != nil {
		return httpkit.Reply{}, err
	}

	job, err := s.exportJobsStore().Create(r.Context(), exports.CreateParams{
		Principal:       p,
		CanReadPayloads: canReadPayloads,
		Format:          format,
		JSONLFormat:     jsonlFormatPtr,
		Filters:         exports.SnapshotFromFilters(filters),
		RequestedFields: body.Fields,
		EffectiveFields: effectiveFields,
		MaxRows:         maxRows,
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusAccepted, Body: job}, nil
}

func (s *API) listRequestExports(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			return httpkit.Reply{}, problem.Fail(http.StatusBadRequest, "invalid_limit", "Use a limit between 1 and 100.")
		}
		limit = parsed
	}
	items, err := s.exportJobsStore().List(r.Context(), exports.PrincipalKey(p), limit)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(requestExportListResponse{Items: items}), nil
}

func (s *API) getRequestExport(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	job, err := s.exportJobsStore().Get(r.Context(), id, exports.PrincipalKey(p))
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(job), nil
}

func (s *API) cancelRequestExport(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	job, err := s.exportJobsStore().RequestCancel(r.Context(), id, exports.PrincipalKey(p))
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(job), nil
}

func (s *API) deleteRequestExport(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err := s.exportJobsStore().Delete(r.Context(), id, exports.PrincipalKey(p)); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, nil
}

func (s *API) authorizeDownload(ctx context.Context, p authz.Principal, job exports.Job) error {
	if p.Authorize(authz.Usage) != nil {
		return problem.Forbidden()
	}
	if job.AllProjects && !p.AllProjects {
		return problem.Forbidden()
	}
	for _, projectID := range job.ProjectIDs {
		if err := p.Project(&projectID, authz.View); err != nil {
			return problem.Forbidden()
		}
	}
	if job.Filters.ProjectID != nil {
		if err := p.Project(job.Filters.ProjectID, authz.View); err != nil {
			return problem.Forbidden()
		}
	}
	needsPayloads := job.Filters.Search != nil || (job.CanReadPayloads && slices.ContainsFunc(job.EffectiveFields, reports.IsPayloadExportField))
	if needsPayloads && p.Authorize(authz.ReadPayloads) != nil {
		return problem.Forbidden()
	}
	denied, err := reports.LoadDeniedFields(ctx, s.Access.Pool)
	if err != nil {
		return err
	}
	for _, field := range job.EffectiveFields {
		if slices.Contains(denied, field) {
			return problem.Forbidden()
		}
	}
	return nil
}

func (s *API) downloadRequestExport(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	id, err := httpkit.IDParam(r, "export_id")
	if err != nil {
		return err
	}
	job, err := s.exportJobsStore().Get(r.Context(), id, exports.PrincipalKey(p))
	if err != nil {
		return err
	}
	if err := s.authorizeDownload(r.Context(), p, job); err != nil {
		return err
	}
	switch job.Status {
	case exports.StatusExpired:
		return problem.Fail(http.StatusGone, "export_expired", "This export artifact has expired and is no longer available for download.")
	case exports.StatusCompleted:
	default:
		return problem.Fail(http.StatusConflict, "export_not_ready", fmt.Sprintf("Export job is %s and not ready for download.", job.Status))
	}
	if job.ExpiresAt != nil && !job.ExpiresAt.After(time.Now().UTC()) {
		return problem.Fail(http.StatusGone, "export_expired", "This export artifact has expired and is no longer available for download.")
	}
	if job.ArtifactRef == nil || *job.ArtifactRef == "" || s.Artifacts == nil {
		return problem.Fail(http.StatusGone, "export_unavailable", "The export artifact is no longer available.")
	}
	reader, length, err := s.Artifacts.Open(r.Context(), *job.ArtifactRef)
	if errors.Is(err, exports.ErrArtifactNotFound) {
		return problem.Fail(http.StatusGone, "export_unavailable", "The export artifact is no longer available.")
	}
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()

	filename := fmt.Sprintf("olp-requests-%s.%s.gz", job.ID, job.Format)
	if job.ArtifactFilename != nil && *job.ArtifactFilename != "" {
		filename = *job.ArtifactFilename
	}
	contentType := "application/gzip"
	if job.ArtifactContentType != nil && *job.ArtifactContentType != "" {
		contentType = *job.ArtifactContentType
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if length > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, err = io.Copy(w, reader)
	return err
}

func trimOptionalString(v *string) *string {
	if v == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*v)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func parseOptionalUUID(name string, raw *string) (*string, error) {
	trimmed := trimOptionalString(raw)
	if trimmed == nil {
		return nil, nil
	}
	parsed, err := ids.Parse(*trimmed)
	if err != nil {
		return nil, problem.Fail(http.StatusBadRequest, "invalid_filter", fmt.Sprintf("Use a valid UUID for %s.", name))
	}
	return &parsed, nil
}

func parseOptionalRFC3339(name string, raw *string) (*time.Time, error) {
	trimmed := trimOptionalString(raw)
	if trimmed == nil {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, *trimmed)
	if err != nil {
		return nil, problem.Fail(http.StatusBadRequest, "invalid_filter", fmt.Sprintf("Use an RFC3339 timestamp for %s.", name))
	}
	utc := parsed.UTC()
	return &utc, nil
}

func parseExportBodyFilters(raw createRequestExportFilters, p authz.Principal) (reports.RequestFilters, error) {
	providerID, err := parseOptionalUUID("provider_id", raw.ProviderID)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	apiKeyID, err := parseOptionalUUID("api_key_id", raw.APIKeyID)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	projectID, err := parseOptionalUUID("project_id", raw.ProjectID)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	if projectID != nil {
		if err := p.Project(projectID, authz.View); err != nil {
			return reports.RequestFilters{}, err
		}
	}
	requestID, err := parseOptionalUUID("request_id", raw.RequestID)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	startedAfter, err := parseOptionalRFC3339("started_after", raw.StartedAfter)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	startedBefore, err := parseOptionalRFC3339("started_before", raw.StartedBefore)
	if err != nil {
		return reports.RequestFilters{}, err
	}
	var traceID []byte
	if t := trimOptionalString(raw.TraceID); t != nil {
		traceID, err = param.ParseTraceID(*t)
		if err != nil {
			return reports.RequestFilters{}, err
		}
	}
	search := trimOptionalString(raw.Search)
	if search != nil {
		if err := p.Authorize(authz.ReadPayloads); err != nil {
			return reports.RequestFilters{}, err
		}
	}
	if raw.StatusCode != nil && (*raw.StatusCode < 100 || *raw.StatusCode > 599) {
		return reports.RequestFilters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a status_code between 100 and 599.")
	}
	statusClass := trimOptionalString(raw.StatusClass)
	if statusClass != nil {
		lower := strings.ToLower(*statusClass)
		switch lower {
		case "2xx", "4xx", "5xx", "errors":
			statusClass = &lower
		default:
			return reports.RequestFilters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a status_class of 2xx, 4xx, 5xx, or errors.")
		}
	}
	cacheResult := trimOptionalString(raw.CacheResult)
	if cacheResult != nil {
		lower := strings.ToLower(*cacheResult)
		switch lower {
		case "hit", "semantic-hit", "miss", "bypass", "any_hit":
			cacheResult = &lower
		default:
			return reports.RequestFilters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a valid cache_result filter.")
		}
	}
	if raw.FeedbackMin != nil && (*raw.FeedbackMin < reports.FeedbackMinValue || *raw.FeedbackMin > reports.FeedbackMaxValue) {
		return reports.RequestFilters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "feedback_min must be between -10 and 10.")
	}
	if raw.FeedbackMax != nil && (*raw.FeedbackMax < reports.FeedbackMinValue || *raw.FeedbackMax > reports.FeedbackMaxValue) {
		return reports.RequestFilters{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "feedback_max must be between -10 and 10.")
	}

	var attrs []reports.AttributionFilter
	for _, a := range raw.Attributions {
		key := strings.TrimSpace(a.Key)
		if key == "" {
			continue
		}
		attrs = append(attrs, reports.AttributionFilter{Key: key, Value: trimOptionalString(a.Value)})
	}
	attrMatch := ""
	if raw.AttributionMatch != nil {
		attrMatch = strings.ToLower(strings.TrimSpace(*raw.AttributionMatch))
	}

	filters := reports.RequestFilters{
		Route:            trimOptionalString(raw.Route),
		ProviderID:       providerID,
		Model:            trimOptionalString(raw.Model),
		APIKey:           apiKeyID,
		Operation:        trimOptionalString(raw.Operation),
		StatusCode:       raw.StatusCode,
		StatusClass:      statusClass,
		CacheResult:      cacheResult,
		TraceID:          traceID,
		RequestID:        requestID,
		ErrorClass:       trimOptionalString(raw.ErrorClass),
		AttributionKey:   trimOptionalString(raw.AttributionKey),
		AttributionValue: trimOptionalString(raw.AttributionValue),
		Attributions:     attrs,
		AttributionMatch: attrMatch,
		SessionID:        trimOptionalString(raw.SessionID),
		StartedAfter:     startedAfter,
		StartedBefore:    startedBefore,
		HasFeedback:      raw.HasFeedback,
		FeedbackMin:      raw.FeedbackMin,
		FeedbackMax:      raw.FeedbackMax,
		Search:           search,
		HasPayload:       raw.HasPayload,
		GuardrailID:      trimOptionalString(raw.GuardrailID),
		GuardrailOutcome: trimOptionalString(raw.GuardrailOutcome),
		ProjectID:        projectID,
		Projects:         visibleProjects(p),
	}
	return filters, filters.Validate()
}
