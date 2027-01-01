package logs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/export/capture"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/usage"
)

const jsonType = "application/json"

// Ingester serves POST /v1/logs on the gateway data plane.
type Ingester struct {
	keys    consumer.Authenticator
	trusted []netip.Prefix
	store   logStore
	now     func() time.Time
}

// New creates an HTTP handler for POST /v1/logs.
func New(keys consumer.Authenticator, trusted []netip.Prefix, store *Store) *Ingester {
	ingester := &Ingester{keys: keys, trusted: trusted, now: time.Now}
	if store == nil {
		return ingester
	}
	if store.Pool != nil && store.Limiter != nil && store.Auth != nil && store.Log != nil {
		ingester.store = store
	}
	return ingester
}

type logResult struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
}

type batchResponse struct {
	Results []logResult `json:"results"`
}

type errorResponse struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func (i *Ingester) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, body := i.ingest(r)
	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (i *Ingester) clock() time.Time {
	if i.now != nil {
		return i.now().UTC()
	}
	return time.Now().UTC()
}

func (i *Ingester) ingest(r *http.Request) (int, any) {
	now := i.clock()
	token, _ := consumer.Bearer(r.Header.Get("Authorization"))
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Api-Key"))
	}
	authority, failure := consumer.Authenticate(i.keys, r, token, "logs_write", i.trusted, now)
	if failure != nil {
		return failure.Status, apiError(failure.Status, failure.Message)
	}
	if authority.ProjectID == nil || !authority.AllowsResource("logs_write", "", *authority.ProjectID, now) {
		return http.StatusForbidden, apiError(http.StatusForbidden, "This API key cannot write external logs for a project.")
	}
	if i.store == nil {
		return http.StatusServiceUnavailable, apiError(http.StatusServiceUnavailable, "External log ingestion is unavailable.")
	}

	leases, err := i.store.reserve(r.Context(), authority)
	if err != nil {
		if _, ok := errors.AsType[*limits.ExceededError](err); ok {
			return http.StatusTooManyRequests, apiError(http.StatusTooManyRequests, "Log ingestion rate limit exceeded.")
		}
		return http.StatusServiceUnavailable, apiError(http.StatusServiceUnavailable, "Log ingestion limits are unavailable.")
	}
	defer releaseLeases(r.Context(), leases)

	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != jsonType {
		return http.StatusUnsupportedMediaType, apiError(http.StatusUnsupportedMediaType, "Log ingestion requires application/json.")
	}

	body, failureStatus := readLogBody(r)
	if failureStatus != 0 {
		return failureStatus, apiError(failureStatus, "Log request encoding or size is invalid.")
	}

	entries, isBatch, err := decodeEntries(body)
	if err != nil {
		return http.StatusBadRequest, apiError(http.StatusBadRequest, err.Error())
	}

	headerIdemp := ""
	headerReqID := ""
	if !isBatch {
		headerIdemp = r.Header.Get("Idempotency-Key")
		headerReqID = r.Header.Get("X-Request-Id")
	}

	parsed := make([]parsedEntry, 0, len(entries))
	for _, entry := range entries {
		p, err := parseEntry(entry, headerIdemp, headerReqID, now)
		if err != nil {
			return http.StatusBadRequest, apiError(http.StatusBadRequest, err.Error())
		}
		parsed = append(parsed, p)
	}

	results := make([]logResult, 0, len(parsed))
	for _, item := range parsed {
		res, status, errMsg := i.processEntry(r.Context(), authority, item, now)
		if status != 0 {
			return status, apiError(status, errMsg)
		}
		results = append(results, res)
	}

	if isBatch {
		return http.StatusAccepted, batchResponse{Results: results}
	}
	return http.StatusAccepted, results[0]
}

func (i *Ingester) processEntry(ctx context.Context, authority keyauthority.Authority, item parsedEntry, now time.Time) (logResult, int, string) {
	projectID := *authority.ProjectID
	requestID := ids.New()

	provider, err := i.store.resolveProvider(ctx, projectID, item.provider)
	if err != nil {
		return logResult{}, http.StatusServiceUnavailable, "External log ingestion is unavailable."
	}

	result, err := i.store.record(ctx, authority, item.idempotencyKey, requestID, func() (usage.Event, *spanRecord) {
		return i.buildEntry(ctx, authority, item, now, provider, requestID)
	})
	if errors.Is(err, errOutsideWindow) {
		return logResult{}, http.StatusBadRequest, outsideWindowError{field: item.timestampField}.Error()
	}
	if err != nil {
		return logResult{}, http.StatusServiceUnavailable, "External log ingestion is unavailable."
	}
	return result, 0, ""
}

var errOutsideWindow = errors.New("timestamp is outside the accounting window")

type outsideWindowError struct {
	field string
}

func (e outsideWindowError) Error() string {
	field := e.field
	if field == "" {
		field = "timestamp"
	}
	return field + " is outside the accounting window"
}

func (e outsideWindowError) Unwrap() error {
	return errOutsideWindow
}

func (i *Ingester) buildEntry(ctx context.Context, authority keyauthority.Authority, item parsedEntry, now time.Time, provider resolvedProvider, requestID string) (usage.Event, *spanRecord) {
	projectID := *authority.ProjectID
	endUserDigest := i.deriveEndUserDigest(authority.ProjectID, item.metadata.user)

	payloadCaptured := false
	if cm := i.store.captureManager(); cm != nil {
		payloadCaptured = captureExternalPayload(ctx, cm, projectID, authority.ID, endUserDigest, requestID, item, now)
	}

	runtimeGenID := i.store.runtimeGenerationID()
	if runtimeGenID == "" {
		runtimeGenID = uuid.Nil.String()
	}

	var providerIDPtr *string
	if provider.ID != "" {
		pid := provider.ID
		providerIDPtr = &pid
	}
	model := item.model

	credentialSource := ""
	if item.budgetExempt {
		credentialSource = "caller"
	}

	routing := &usage.Routing{
		BudgetExempt:       item.budgetExempt,
		CredentialSource:   credentialSource,
		ProviderRevisionID: provider.ActiveRevisionID,
	}
	if item.streaming {
		mode := "streaming"
		routing.Mode = &mode
	} else {
		mode := "unary"
		routing.Mode = &mode
	}

	attemptID := ids.New()
	committed := item.statusCode != nil && *item.statusCode >= 200 && *item.statusCode <= 299
	attempt := usage.Attempt{
		ID:            attemptID,
		Ordinal:       1,
		ProviderID:    provider.ID,
		UpstreamModel: model,
		StartedAt:     item.startedAt,
		CompletedAt:   item.completedAt,
		StatusCode:    item.statusCode,
		ErrorClass:    item.errorClass,
		Committed:     committed,
		LatencyMS:     item.latencyMS,
		Usage:         &item.usage,
		Routing:       routing,
	}

	event := usage.Event{
		Version:             usage.WireVersion,
		EventID:             ids.New(),
		RequestID:           requestID,
		RuntimeGenerationID: runtimeGenID,
		APIKeyID:            authority.ID,
		BudgetGroupID:       authority.BudgetGroup.ID,
		Origin:              usage.OriginExternalLog,
		TraceID:             item.metadata.traceID,
		EndUserDigest:       endUserDigest,
		Attribution:         item.metadata.attribution,
		ProviderID:          providerIDPtr,
		RouteSlug:           item.routeSlug,
		UpstreamModel:       &model,
		Operation:           item.operation,
		Surface:             item.surface,
		RequestStartedAt:    item.startedAt,
		RequestCompletedAt:  item.completedAt,
		ObservedAt:          item.completedAt,
		StatusCode:          item.statusCode,
		ErrorClass:          item.errorClass,
		Committed:           committed,
		LatencyMS:           item.latencyMS,
		UsageQuantities:     item.usage.UsageQuantities,
		UsageComplete:       item.usage.Evidence.Complete(),
		Unpriced:            provider.ID == "",
		PayloadCaptured:     payloadCaptured,
		Attempts:            []usage.Attempt{attempt},
	}

	if item.metadata.traceID != "" && item.metadata.spanID != "" {
		spanStatus := int32(0)
		if item.statusCode != nil {
			if *item.statusCode >= 200 && *item.statusCode <= 299 {
				spanStatus = 1
			} else if *item.statusCode >= 400 {
				spanStatus = 2
			}
		}
		var httpStatus *int64
		if item.statusCode != nil {
			v := int64(*item.statusCode)
			httpStatus = &v
		}
		span := spanRecord{
			TraceID:    item.metadata.traceID,
			SpanID:     item.metadata.spanID,
			ParentID:   item.metadata.parentSpanID,
			StartNanos: uint64(max(item.startedAt.UnixNano(), 0)),
			EndNanos:   uint64(max(item.completedAt.UnixNano(), 0)),
			Category:   spanCategoryForOperation(item.operation),
			Status:     spanStatus,
			Attributes: spanAttributes{
				InputTokens:  item.usage.InputTokens,
				OutputTokens: item.usage.OutputTokens,
				HTTPStatus:   httpStatus,
			},
		}
		return event, &span
	}
	return event, nil
}

func (i *Ingester) deriveEndUserDigest(projectID *string, user string) string {
	user = strings.TrimSpace(user)
	if user == "" {
		return ""
	}
	if digester, ok := i.keys.(interface{ EndUserDigest(*string, string) string }); ok {
		return digester.EndUserDigest(projectID, user)
	}
	proj := ""
	if projectID != nil {
		proj = *projectID
	}
	sum := sha256.Sum256([]byte(proj + "\x00" + user))
	return hex.EncodeToString(sum[:])
}

func captureExternalPayload(ctx context.Context, cm *capture.Manager, projectID, keyID, endUserDigest, requestID string, item parsedEntry, at time.Time) bool {
	if len(item.requestBody) == 0 && len(item.responseBody) == 0 {
		return false
	}
	if len(item.requestBody)+len(item.responseBody) > localPayloadLimit {
		return false
	}
	collector, _ := cm.Resolve(projectID, item.routeSlug, keyID, endUserDigest, requestID, false)
	if collector == nil {
		return false
	}
	if len(item.requestBody) > 0 {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(item.requestBody, &doc); err == nil && len(doc) > 0 {
			collector.CaptureDocument(doc)
		}
	}
	if len(item.responseBody) > 0 {
		format := inferWireFormat(item.surface, "")
		collector.CaptureResponse(format, item.responseBody)
		// Also extract plain output text if the response was not a standard wire envelope.
		var probe map[string]any
		if err := json.Unmarshal(item.responseBody, &probe); err != nil {
			collector.CaptureExternalOutput(string(item.responseBody))
		}
	}
	outcome := "success"
	if item.errorClass != nil {
		outcome = "failure"
	}
	return collector.Finish(ctx, capture.Identity{
		Route:         item.routeSlug,
		ProjectID:     projectID,
		KeyID:         keyID,
		EndUserDigest: endUserDigest,
		TraceID:       item.metadata.traceID,
		SpanID:        item.metadata.spanID,
		Outcome:       outcome,
		Mode:          capture.ModeOf(item.streaming),
	}, at)
}

func spanCategoryForOperation(operation string) string {
	switch operation {
	case "generation":
		return "chat"
	case "embeddings":
		return "embeddings"
	default:
		return "other"
	}
}

func readLogBody(r *http.Request) ([]byte, int) {
	data, err := httpwire.Decode(r.Body, r.Header.Get("Content-Encoding"), logBodyLimit)
	if err == nil {
		return data, 0
	}
	switch {
	case errors.Is(err, httpwire.ErrEncodingUnsupported):
		return nil, http.StatusUnsupportedMediaType
	case errors.Is(err, httpwire.ErrBodyTooLarge):
		return nil, http.StatusRequestEntityTooLarge
	default:
		return nil, http.StatusBadRequest
	}
}

func apiError(status int, message string) errorResponse {
	var resp errorResponse
	resp.Error.Message = message
	switch status {
	case http.StatusUnauthorized:
		resp.Error.Type = "authentication_error"
	case http.StatusForbidden:
		resp.Error.Type = "permission_error"
	case http.StatusTooManyRequests:
		resp.Error.Type = "rate_limit_error"
	case http.StatusServiceUnavailable:
		resp.Error.Type = "service_unavailable"
	default:
		resp.Error.Type = "invalid_request_error"
	}
	return resp
}
