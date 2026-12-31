package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage"
)

// RequestFilters narrow the request explorer. Every field is optional; the
// provider and model filters match a request through its attempts, so a request
// that failed over is found by either provider it touched.
type RequestFilters struct {
	Route       *string
	ProviderID  *string
	Model       *string
	APIKey      *string
	Operation   *string
	StatusCode  *int
	StatusClass *string
	CacheResult *string
	TraceID     []byte
	RequestID   *string
	ErrorClass  *string
	// AttributionKey keeps requests carrying that attribution key;
	// AttributionValue, which requires the key, also matches its value.
	AttributionKey   *string
	AttributionValue *string
	Attributions     []AttributionFilter
	AttributionMatch string
	SessionID        *string
	StartedAfter     *time.Time
	StartedBefore    *time.Time
	HasFeedback      *bool
	FeedbackMin      *float64
	FeedbackMax      *float64
	Search           *string
	HasPayload       *bool
	GuardrailID      *string
	GuardrailOutcome *string
	Projects         ProjectScope
	ProjectID        *string
}

// TokenTotals holds the 12 billed token counters shared by request and attempt summaries.
type TokenTotals struct {
	InputTokens             *int64 `json:"input_tokens"`
	OutputTokens            *int64 `json:"output_tokens"`
	CachedInputTokens       *int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens   *int64 `json:"cache_write_input_tokens"`
	CacheWrite5MInputTokens *int64 `json:"cache_write_5m_input_tokens"`
	CacheWrite1HInputTokens *int64 `json:"cache_write_1h_input_tokens"`
	AudioInputTokens        *int64 `json:"audio_input_tokens"`
	CachedAudioInputTokens  *int64 `json:"cached_audio_input_tokens"`
	AudioOutputTokens       *int64 `json:"audio_output_tokens"`
	ImageInputTokens        *int64 `json:"image_input_tokens"`
	CachedImageInputTokens  *int64 `json:"cached_image_input_tokens"`
	ImageOutputTokens       *int64 `json:"image_output_tokens"`
}

// RetainedCounters holds the scalar retained-resource usage counters shared by
// request list, export, detail, and attempt summaries.
type RetainedCounters struct {
	TrainingTokens     *int64  `json:"training_tokens"`
	StorageByteSeconds *string `json:"storage_byte_seconds"`
	CacheTokenSeconds  *string `json:"cache_token_seconds"`
}

// RetainedTotals holds the 4 retained-resource usage counters shared by request detail and attempt summaries.
type RetainedTotals struct {
	RetainedCounters
	ContainerSessions map[string]int64 `json:"container_sessions"`
}

// RequestListItem is one lean row of the request explorer: the request's core
// metadata plus the usage its attempts accounted for, omitting heavy JSONB
// fields (attribution, guardrail_decisions, container_sessions). Token totals
// and money are absent (null) when no fact exists yet, which is different from zero.
type RequestListItem struct {
	RetainedCounters
	CacheResult          *string    `json:"cache_result"`
	EvaluatorGuardrailID *string    `json:"evaluator_guardrail_id,omitempty"`
	BudgetBoundary       string     `json:"budget_boundary,omitempty"`
	ID                   string     `json:"id"`
	TraceID              *string    `json:"trace_id,omitempty"`
	SessionID            *string    `json:"session_id,omitempty"`
	RuntimeGenerationID  string     `json:"runtime_generation_id"`
	APIKeyID             *string    `json:"api_key_id"`
	Origin               string     `json:"origin"`
	ParentRequestID      *string    `json:"parent_request_id"`
	Route                string     `json:"route"`
	Operation            string     `json:"operation"`
	Surface              string     `json:"surface"`
	StartedAt            time.Time  `json:"started_at"`
	CompletedAt          *time.Time `json:"completed_at"`
	StatusCode           *int32     `json:"status_code"`
	ErrorClass           *string    `json:"error_class"`
	TotalLatencyMS       *int64     `json:"total_latency_ms"`
	FirstByteMS          *int64     `json:"first_byte_ms"`
	AttemptCount         int32      `json:"attempt_count"`
	TokenTotals
	EstimatedCost   *string  `json:"estimated_cost"`
	Charge          *string  `json:"charge"`
	Currency        *string  `json:"currency"`
	Unpriced        *bool    `json:"unpriced"`
	UsageComplete   *bool    `json:"usage_complete"`
	EndUserDigest   string   `json:"end_user_digest"`
	PayloadCaptured bool     `json:"payload_captured"`
	FeedbackCount   int64    `json:"feedback_count"`
	FeedbackScore   *float64 `json:"feedback_score"`
}

// RequestExportRow is one row for CSV export: the lean request fields plus
// aggregated container sessions, without reading guardrail_decisions or the
// full attribution map.
type RequestExportRow struct {
	RequestListItem
	ContainerSessions map[string]int64
}

// RequestSummary is the full request header returned by detail reads, adding
// attribution, guardrail decisions, and container sessions to RequestListItem.
type RequestSummary struct {
	RequestListItem
	ContainerSessions  map[string]int64     `json:"container_sessions"`
	Attribution        map[string]string    `json:"attribution"`
	GuardrailDecisions []guardrail.Evidence `json:"guardrail_decisions"`
}

// AttemptDetail is one provider attempt of a request, with the routing
// provenance that explains why this provider served it and the charge evidence
// that explains what it cost.
type AttemptDetail struct {
	InvocationCount *int64 `json:"invocation_count"`
	RetainedTotals
	GuardrailDecisions []guardrail.Evidence `json:"guardrail_decisions,omitempty"`
	Routing            *usage.Routing       `json:"routing"`
	ID                 string               `json:"id"`
	Ordinal            int32                `json:"ordinal"`
	ProviderID         string               `json:"provider_id"`
	ProviderName       string               `json:"provider_name"`
	ProviderRequestID  *string              `json:"provider_request_id,omitempty"`
	UpstreamModel      string               `json:"upstream_model"`
	StartedAt          time.Time            `json:"started_at"`
	CompletedAt        *time.Time           `json:"completed_at"`
	StatusCode         *int32               `json:"status_code"`
	ErrorClass         *string              `json:"error_class"`
	Committed          bool                 `json:"committed"`
	LatencyMS          *int64               `json:"latency_ms"`
	FirstByteMS        *int64               `json:"first_byte_ms"`
	ChargeStatus       *string              `json:"charge_status"`
	UsageObserved      *bool                `json:"usage_observed"`
	UsageComplete      *bool                `json:"usage_complete"`
	TokenTotals
	MediaUnits         *string          `json:"media_units"`
	ToolCalls          map[string]int64 `json:"tool_calls"`
	Batch              *bool            `json:"batch"`
	PricingComponents  []string         `json:"pricing_components"`
	EstimatedCost      *string          `json:"estimated_cost"`
	Currency           *string          `json:"currency"`
	Unpriced           *bool            `json:"unpriced"`
	PricingRevisionID  *string          `json:"pricing_revision_id"`
	CommitmentWeight   *string          `json:"commitment_weight"`
	CommitmentAmount   *string          `json:"commitment_amount"`
	CommitmentPeriod   *string          `json:"commitment_period"`
	DiscountID         *string          `json:"discount_id"`
	Charge             *string          `json:"charge"`
	RateCardRevisionID *string          `json:"rate_card_revision_id"`
}

// RequestDetail is one request with its attempt timeline.
type RequestDetail struct {
	TraceURL *string `json:"trace_url,omitempty"`
	RequestSummary
	CacheLookupReason     *usage.CacheLookupReason `json:"cache_lookup_reason,omitempty"`
	Attempts              []AttemptDetail          `json:"attempts"`
	Feedback              []FeedbackEntry          `json:"feedback"`
	LocalPayloadAvailable bool                     `json:"local_payload_available"`
	LocalPayloadExpiresAt *time.Time               `json:"local_payload_expires_at"`
}

// requestListSelectColumns projects the lean request metadata and scalar usage
// totals shared by list, export, and detail queries.
const requestListSelectColumns = `r.id::text, encode(r.trace_id, 'hex'), NULLIF(r.attribution->>'session', ''), r.runtime_generation_id::text, r.api_key_id::text,
        r.route_slug, r.operation, r.surface, r.started_at, r.completed_at,
        r.status_code::int, r.error_class, r.total_latency_ms::bigint, r.first_byte_ms::bigint,
        r.attempt_count::int, u.input_tokens, u.output_tokens, u.cached_input_tokens,
        u.cache_write_input_tokens, u.cache_write_5m_input_tokens, u.cache_write_1h_input_tokens,
        u.audio_input_tokens, u.cached_audio_input_tokens, u.audio_output_tokens,
        u.image_input_tokens, u.cached_image_input_tokens, u.image_output_tokens,
        u.estimated_cost, u.charge, u.currency, u.unpriced, u.usage_complete, r.end_user_digest,
        r.origin, r.parent_request_id::text, r.budget_boundary, r.payload_captured, r.evaluator_guardrail_id::text, r.cache_result, u.training_tokens, u.storage_byte_seconds, u.cache_token_seconds,
        COALESCE(fb.feedback_count, 0), fb.feedback_score`

const requestUsageTotalsSelect = `SUM(f.training_tokens)::bigint AS training_tokens,
             SUM(f.storage_byte_seconds)::text AS storage_byte_seconds,
             SUM(f.cache_token_seconds)::text AS cache_token_seconds,
             SUM(f.input_tokens)::bigint AS input_tokens,
             SUM(f.output_tokens)::bigint AS output_tokens,
             SUM(f.cached_input_tokens)::bigint AS cached_input_tokens,
             SUM(f.cache_write_input_tokens)::bigint AS cache_write_input_tokens,
             SUM(f.cache_write_5m_input_tokens)::bigint AS cache_write_5m_input_tokens,
             SUM(f.cache_write_1h_input_tokens)::bigint AS cache_write_1h_input_tokens,
             SUM(f.audio_input_tokens)::bigint AS audio_input_tokens,
             SUM(f.cached_audio_input_tokens)::bigint AS cached_audio_input_tokens,
             SUM(f.audio_output_tokens)::bigint AS audio_output_tokens,
             SUM(f.image_input_tokens)::bigint AS image_input_tokens,
             SUM(f.cached_image_input_tokens)::bigint AS cached_image_input_tokens,
             SUM(f.image_output_tokens)::bigint AS image_output_tokens,
             SUM(f.estimated_cost)::text AS estimated_cost,
             SUM(f.charge)::text AS charge,
             btrim(MAX(f.currency)) AS currency, BOOL_OR(f.unpriced) AS unpriced,
             BOOL_AND(f.charge_status = 'not_billable' OR f.usage_complete) AS usage_complete`

const requestUsageContainerSessionsSelect = `(SELECT jsonb_object_agg(tier,quantity) FROM (SELECT e.key AS tier,sum(e.value::bigint) AS quantity FROM jsonb_array_elements(COALESCE(jsonb_agg(f.container_sessions) FILTER (WHERE f.container_sessions IS NOT NULL AND f.container_sessions<>'{}'::jsonb),'[]'::jsonb)) cs CROSS JOIN LATERAL jsonb_each_text(cs) e GROUP BY e.key) counts) AS container_sessions`

const requestFeedbackAggregateJoin = ` LEFT JOIN LATERAL (
      SELECT COUNT(*)::bigint AS feedback_count,
             CASE WHEN SUM(rf.weight) > 0 THEN SUM(rf.value * rf.weight) / SUM(rf.weight) ELSE AVG(rf.value) END AS feedback_score
        FROM olp.request_feedback rf
       WHERE rf.request_id = r.id AND rf.request_started_at = r.started_at
    ) fb ON true`

// The lateral joins are filtered by HAVING so a request with no facts yet
// reports null totals rather than zeros it never earned.
const requestListUsageJoin = `
    FROM olp.requests r LEFT JOIN LATERAL (
      SELECT ` + requestUsageTotalsSelect + `
        FROM olp.attempt_usage_facts f
       WHERE f.request_id = r.id AND f.request_started_at = r.started_at
      HAVING count(*) > 0
    ) u ON true` + requestFeedbackAggregateJoin

const requestContainerUsageJoin = `
    FROM olp.requests r LEFT JOIN LATERAL (
      SELECT ` + requestUsageContainerSessionsSelect + `,
             ` + requestUsageTotalsSelect + `
        FROM olp.attempt_usage_facts f
       WHERE f.request_id = r.id AND f.request_started_at = r.started_at
      HAVING count(*) > 0
    ) u ON true` + requestFeedbackAggregateJoin

// requestListProjection omits r.attribution, r.guardrail_decisions, and the
// nested container_sessions lateral aggregation for trace request views.
const requestListProjection = requestListSelectColumns + requestListUsageJoin

// requestDetailProjection loads full attribution, guardrail_decisions, and
// container_sessions for single-request detail inspection.
const requestDetailProjection = requestListSelectColumns + `, r.attribution, r.guardrail_decisions, u.container_sessions` + requestContainerUsageJoin

const requestListColumns = "SELECT " + requestListProjection

const matchedRequestSelectColumns = `r.id, r.trace_id, NULLIF(r.attribution->>'session', '') AS session_id, r.runtime_generation_id, r.api_key_id,
        r.route_slug, r.operation, r.surface, r.started_at, r.completed_at,
        r.status_code, r.error_class, r.total_latency_ms, r.first_byte_ms,
        r.attempt_count, r.end_user_digest, r.origin, r.parent_request_id,
        r.budget_boundary, r.payload_captured, r.evaluator_guardrail_id, r.cache_result`

const requestPageSelectColumns = `r.id::text, encode(r.trace_id, 'hex'), r.session_id, r.runtime_generation_id::text, r.api_key_id::text,
        r.route_slug, r.operation, r.surface, r.started_at, r.completed_at,
        r.status_code::int, r.error_class, r.total_latency_ms::bigint, r.first_byte_ms::bigint,
        r.attempt_count::int, u.input_tokens, u.output_tokens, u.cached_input_tokens,
        u.cache_write_input_tokens, u.cache_write_5m_input_tokens, u.cache_write_1h_input_tokens,
        u.audio_input_tokens, u.cached_audio_input_tokens, u.audio_output_tokens,
        u.image_input_tokens, u.cached_image_input_tokens, u.image_output_tokens,
        u.estimated_cost, u.charge, u.currency, u.unpriced, u.usage_complete, r.end_user_digest,
        r.origin, r.parent_request_id::text, r.budget_boundary, r.payload_captured, r.evaluator_guardrail_id::text, r.cache_result, u.training_tokens, u.storage_byte_seconds, u.cache_token_seconds`

const requestFeedbackScoreExpr = `CASE WHEN SUM(rf.weight) > 0 THEN SUM(rf.value * rf.weight) / SUM(rf.weight) ELSE AVG(rf.value) END`

const requestFeedbackEntriesAggExpr = `jsonb_agg(jsonb_build_object(
        'id', rf.id::text,
        'request_id', rf.request_id::text,
        'trace_id', encode(rf.trace_id, 'hex'),
        'value', rf.value,
        'weight', rf.weight,
        'source', rf.source,
        'metadata', rf.metadata,
        'created_by', rf.created_by::text,
        'created_at', rf.created_at
      ) ORDER BY rf.created_at DESC, rf.id DESC)`

type requestPageQueryOptions struct {
	cursor                   *usage.Cursor
	limit                    int64
	includeContainerSessions bool
	includeAttemptModel      bool
	includeFeedbackEntries   bool
	includeCapturedPayload   bool
}

func (f RequestFilters) hasFeedbackFilter() bool {
	return f.HasFeedback != nil || f.FeedbackMin != nil || f.FeedbackMax != nil
}

// buildRequestPageQuery builds a single page-scoped CTE statement for request
// listing and CSV/JSONL exports. Matched requests are filtered, ordered, and
// limited first so usage, feedback, and attempt-model aggregations run once per
// matched set rather than via per-row lateral or correlated subqueries.
func buildRequestPageQuery(f RequestFilters, opts requestPageQueryOptions) filterQuery {
	var query filterQuery
	hasFeedbackFilter := f.hasFeedbackFilter()
	excludeFeedback := f.HasFeedback != nil && !*f.HasFeedback

	if hasFeedbackFilter {
		query.push("WITH feedback_agg AS (SELECT rf.request_id, rf.request_started_at")
		if !excludeFeedback {
			query.push(", COUNT(*)::bigint AS feedback_count, " + requestFeedbackScoreExpr + " AS feedback_score")
			if opts.includeFeedbackEntries {
				query.push(", " + requestFeedbackEntriesAggExpr + " AS feedback_entries")
			}
		}
		query.push(" FROM olp.request_feedback rf WHERE true")
		if f.RequestID != nil {
			query.push(" AND rf.request_id = " + query.bind(*f.RequestID) + "::uuid")
		}
		if f.StartedAfter != nil {
			query.pushBind(" AND rf.request_started_at >= ", *f.StartedAfter)
		}
		if f.StartedBefore != nil {
			query.pushBind(" AND rf.request_started_at < ", *f.StartedBefore)
		}
		query.push(" GROUP BY rf.request_id, rf.request_started_at), matched_requests AS MATERIALIZED (SELECT " + matchedRequestSelectColumns)
		if excludeFeedback {
			query.push(", 0::bigint AS feedback_count, NULL::double precision AS feedback_score")
			if opts.includeFeedbackEntries {
				query.push(", '[]'::jsonb AS feedback_entries")
			}
			query.push(" FROM olp.requests r LEFT JOIN feedback_agg fb ON fb.request_id = r.id AND fb.request_started_at = r.started_at WHERE true")
			f.pushWithoutFeedback(&query)
			query.push(" AND fb.request_id IS NULL")
		} else {
			query.push(", fb.feedback_count, fb.feedback_score")
			if opts.includeFeedbackEntries {
				query.push(", COALESCE(fb.feedback_entries, '[]'::jsonb) AS feedback_entries")
			}
			query.push(" FROM olp.requests r JOIN feedback_agg fb ON fb.request_id = r.id AND fb.request_started_at = r.started_at WHERE true")
			f.pushWithoutFeedback(&query)
			if f.FeedbackMin != nil {
				query.pushBind(" AND fb.feedback_score >= ", *f.FeedbackMin)
			}
			if f.FeedbackMax != nil {
				query.pushBind(" AND fb.feedback_score <= ", *f.FeedbackMax)
			}
		}
	} else {
		query.push("WITH matched_requests AS MATERIALIZED (SELECT " + matchedRequestSelectColumns + " FROM olp.requests r WHERE true")
		f.pushWithoutFeedback(&query)
	}

	if opts.cursor != nil {
		query.push(" AND (r.started_at, r.id) < (" + query.bind(opts.cursor.At) + ", " + query.bind(opts.cursor.ID) + ")")
	}
	query.push(" ORDER BY r.started_at DESC, r.id DESC LIMIT " + query.bind(opts.limit) + ")")

	if opts.includeContainerSessions {
		query.push(`, usage_totals AS MATERIALIZED (
      SELECT totals.*, cs.container_sessions
        FROM (
          SELECT f.request_id, f.request_started_at, ` + requestUsageTotalsSelect + `
            FROM olp.attempt_usage_facts f
            JOIN matched_requests m ON f.request_id = m.id AND f.request_started_at = m.started_at
           GROUP BY f.request_id, f.request_started_at
        ) totals
        LEFT JOIN (
          SELECT request_id, request_started_at, jsonb_object_agg(tier, quantity) AS container_sessions
            FROM (
              SELECT f.request_id, f.request_started_at, e.key AS tier, SUM(e.value::bigint) AS quantity
                FROM olp.attempt_usage_facts f
                JOIN matched_requests m ON f.request_id = m.id AND f.request_started_at = m.started_at,
                     jsonb_each_text(f.container_sessions) AS e
               WHERE f.container_sessions IS NOT NULL AND f.container_sessions <> '{}'::jsonb
               GROUP BY f.request_id, f.request_started_at, e.key
            ) counts
           GROUP BY request_id, request_started_at
        ) cs ON cs.request_id = totals.request_id AND cs.request_started_at = totals.request_started_at
    )`)
	} else {
		query.push(`, usage_totals AS MATERIALIZED (
      SELECT f.request_id, f.request_started_at, ` + requestUsageTotalsSelect + `
        FROM olp.attempt_usage_facts f
        JOIN matched_requests m ON f.request_id = m.id AND f.request_started_at = m.started_at
       GROUP BY f.request_id, f.request_started_at
    )`)
	}

	if !hasFeedbackFilter {
		query.push(`, feedback_totals AS MATERIALIZED (
      SELECT rf.request_id, rf.request_started_at,
             COUNT(*)::bigint AS feedback_count,
             ` + requestFeedbackScoreExpr + ` AS feedback_score`)
		if opts.includeFeedbackEntries {
			query.push(`, ` + requestFeedbackEntriesAggExpr + ` AS feedback_entries`)
		}
		query.push(`
        FROM olp.request_feedback rf
        JOIN matched_requests m ON rf.request_id = m.id AND rf.request_started_at = m.started_at
       GROUP BY rf.request_id, rf.request_started_at
    )`)
	}

	if opts.includeAttemptModel {
		query.push(`, attempt_models AS MATERIALIZED (
      SELECT DISTINCT ON (a.request_id, a.request_started_at)
             a.request_id, a.request_started_at, a.upstream_model
        FROM olp.attempts a
        JOIN matched_requests m ON a.request_id = m.id AND a.request_started_at = m.started_at
       ORDER BY a.request_id, a.request_started_at, a.committed DESC, a.ordinal DESC
    )`)
	}

	query.push(" SELECT " + requestPageSelectColumns)
	if hasFeedbackFilter {
		query.push(", r.feedback_count, r.feedback_score")
	} else {
		query.push(", COALESCE(fb.feedback_count, 0), fb.feedback_score")
	}
	if opts.includeContainerSessions {
		query.push(", u.container_sessions")
	}
	if opts.includeAttemptModel {
		query.push(", am.upstream_model")
	}
	if opts.includeFeedbackEntries {
		if hasFeedbackFilter {
			query.push(", r.feedback_entries")
		} else {
			query.push(", COALESCE(fb.feedback_entries, '[]'::jsonb)")
		}
	}
	if opts.includeCapturedPayload {
		query.push(", (SELECT k.project_id::text FROM olp.api_keys k WHERE k.id = r.api_key_id)" +
			", (cp.request_id IS NOT NULL), cp.input, cp.output, cp.tool_calls")
	}

	query.push(" FROM matched_requests r LEFT JOIN usage_totals u ON u.request_id = r.id AND u.request_started_at = r.started_at")
	if !hasFeedbackFilter {
		query.push(" LEFT JOIN feedback_totals fb ON fb.request_id = r.id AND fb.request_started_at = r.started_at")
	}
	if opts.includeAttemptModel {
		query.push(" LEFT JOIN attempt_models am ON am.request_id = r.id AND am.request_started_at = r.started_at")
	}
	if opts.includeCapturedPayload {
		query.push(" LEFT JOIN olp.request_captured_payloads cp ON cp.request_id = r.id AND cp.expires_at > now()")
	}
	query.push(" ORDER BY r.started_at DESC, r.id DESC")
	return query
}

func (s *RequestListItem) scanTargets() []any {
	return []any{&s.ID, &s.TraceID, &s.SessionID, &s.RuntimeGenerationID, &s.APIKeyID, &s.Route, &s.Operation, &s.Surface,
		&s.StartedAt, &s.CompletedAt, &s.StatusCode, &s.ErrorClass, &s.TotalLatencyMS,
		&s.FirstByteMS, &s.AttemptCount, &s.InputTokens, &s.OutputTokens, &s.CachedInputTokens,
		&s.CacheWriteInputTokens, &s.CacheWrite5MInputTokens, &s.CacheWrite1HInputTokens,
		&s.AudioInputTokens, &s.CachedAudioInputTokens, &s.AudioOutputTokens,
		&s.ImageInputTokens, &s.CachedImageInputTokens, &s.ImageOutputTokens,
		&s.EstimatedCost, &s.Charge, &s.Currency, &s.Unpriced, &s.UsageComplete, &s.EndUserDigest,
		&s.Origin, &s.ParentRequestID, &s.BudgetBoundary, &s.PayloadCaptured, &s.EvaluatorGuardrailID, &s.CacheResult, &s.TrainingTokens, &s.StorageByteSeconds, &s.CacheTokenSeconds,
		&s.FeedbackCount, &s.FeedbackScore}
}

func (s *RequestExportRow) scanTargets() []any {
	return append(s.RequestListItem.scanTargets(), &s.ContainerSessions)
}

func (s *RequestSummary) scanTargets() []any {
	return append(s.RequestListItem.scanTargets(), &s.Attribution, &s.GuardrailDecisions, &s.ContainerSessions)
}

// normalize pins the timestamps to UTC so the JSON always renders as Z.
func (s *RequestListItem) normalize() {
	s.StartedAt = s.StartedAt.UTC()
	if s.CompletedAt != nil {
		completed := s.CompletedAt.UTC()
		s.CompletedAt = &completed
	}
}

// ListRequests pages the request explorer newest first. The page is keyed by
// (started_at, id) rather than an offset, so rows arriving during paging cannot
// shift a reader onto a page it has already seen.
func ListRequests(ctx context.Context, q database.Queryer, f RequestFilters, cursor *usage.Cursor, limit int) ([]RequestListItem, *string, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	query := buildRequestPageQuery(f, requestPageQueryOptions{
		cursor: cursor,
		limit:  int64(limit) + 1,
	})
	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list requests: %w", err)
	}
	defer rows.Close()
	items := []RequestListItem{}
	for rows.Next() {
		var item RequestListItem
		if err = rows.Scan(item.scanTargets()...); err != nil {
			return nil, nil, fmt.Errorf("list requests: %w", err)
		}
		item.normalize()
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list requests: %w", err)
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		token := usage.EncodeCursor(last.StartedAt, last.ID)
		next = &token
	}
	return items, next, nil
}

// push appends the explorer's filters. Provider and model are attempt
// properties, so they are matched against retained attempts, not expiring usage facts.
func (f RequestFilters) push(q *filterQuery) {
	f.pushWithoutFeedback(q)
	if f.HasFeedback != nil {
		if *f.HasFeedback {
			q.push(" AND EXISTS (SELECT 1 FROM olp.request_feedback filter_fb WHERE filter_fb.request_id = r.id AND filter_fb.request_started_at = r.started_at)")
		} else {
			q.push(" AND NOT EXISTS (SELECT 1 FROM olp.request_feedback filter_fb WHERE filter_fb.request_id = r.id AND filter_fb.request_started_at = r.started_at)")
		}
	}
	if f.FeedbackMin != nil || f.FeedbackMax != nil {
		scoreExpr := "(SELECT CASE WHEN SUM(filter_fb.weight) > 0 THEN SUM(filter_fb.value * filter_fb.weight) / SUM(filter_fb.weight) ELSE AVG(filter_fb.value) END FROM olp.request_feedback filter_fb WHERE filter_fb.request_id = r.id AND filter_fb.request_started_at = r.started_at)"
		if f.FeedbackMin != nil {
			q.pushBind(" AND "+scoreExpr+" >= ", *f.FeedbackMin)
		}
		if f.FeedbackMax != nil {
			q.pushBind(" AND "+scoreExpr+" <= ", *f.FeedbackMax)
		}
	}
}

func (f RequestFilters) pushWithoutFeedback(q *filterQuery) {
	if !f.Projects.all {
		q.push(" AND r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(" + q.bind(f.Projects.ids) + "::uuid[]))")
	}
	if f.ProjectID != nil {
		q.push(" AND " + requestProjectExpression + " = " + q.bind(*f.ProjectID) + "::uuid")
	}
	if f.Route != nil {
		q.pushBind(" AND r.route_slug = ", *f.Route)
	}
	if f.ProviderID != nil || f.Model != nil {
		q.push(" AND EXISTS (SELECT 1 FROM olp.attempts filter_attempt" +
			" WHERE filter_attempt.request_id = r.id AND filter_attempt.request_started_at = r.started_at")
		if f.ProviderID != nil {
			q.pushBind(" AND filter_attempt.provider_id = ", *f.ProviderID)
		}
		if f.Model != nil {
			q.pushBind(" AND filter_attempt.upstream_model = ", *f.Model)
		}
		q.push(")")
	}
	if f.APIKey != nil {
		q.pushBind(" AND r.api_key_id = ", *f.APIKey)
	}
	if f.Operation != nil {
		q.pushBind(" AND r.operation = ", *f.Operation)
	}
	if f.RequestID != nil {
		q.push(" AND r.id = " + q.bind(*f.RequestID) + "::uuid")
	}
	if len(f.TraceID) > 0 {
		q.pushBind(" AND r.trace_id = ", f.TraceID)
	}
	if f.StatusCode != nil {
		q.pushBind(" AND r.status_code = ", int32(*f.StatusCode))
	}
	if f.StatusClass != nil {
		switch *f.StatusClass {
		case "2xx":
			q.push(" AND r.status_code >= 200 AND r.status_code < 300")
		case "4xx":
			q.push(" AND r.status_code >= 400 AND r.status_code < 500")
		case "5xx":
			q.push(" AND r.status_code >= 500 AND r.status_code < 600")
		case "errors":
			q.push(" AND (r.status_code >= 400 OR r.error_class IS NOT NULL)")
		}
	}
	if f.ErrorClass != nil {
		q.pushBind(" AND r.error_class = ", *f.ErrorClass)
	}
	if f.CacheResult != nil {
		if *f.CacheResult == "any_hit" {
			q.push(" AND r.cache_result IN ('hit', 'semantic-hit')")
		} else {
			q.pushBind(" AND r.cache_result = ", *f.CacheResult)
		}
	}
	appendAttributionFilters(q, "r.attribution", f.AttributionKey, f.AttributionValue, f.Attributions, f.AttributionMatch, f.SessionID)
	appendGuardrailContainment(q, f.GuardrailID, f.GuardrailOutcome, nil, nil)
	if f.StartedAfter != nil {
		q.pushBind(" AND r.started_at >= ", *f.StartedAfter)
	}
	if f.StartedBefore != nil {
		q.pushBind(" AND r.started_at < ", *f.StartedBefore)
	}
	if f.Search != nil {
		q.push(" AND EXISTS (SELECT 1 FROM olp.request_captured_payloads filter_cp WHERE filter_cp.request_id = r.id AND filter_cp.expires_at > now() AND filter_cp.search_vector @@ websearch_to_tsquery('english', " + q.bind(*f.Search) + "))")
	} else if f.HasPayload != nil {
		if *f.HasPayload {
			q.push(" AND EXISTS (SELECT 1 FROM olp.request_captured_payloads filter_cp WHERE filter_cp.request_id = r.id AND filter_cp.expires_at > now())")
		} else {
			q.push(" AND NOT EXISTS (SELECT 1 FROM olp.request_captured_payloads filter_cp WHERE filter_cp.request_id = r.id AND filter_cp.expires_at > now())")
		}
	}
}

func ReadRequestExport(ctx context.Context, q database.Queryer, filters RequestFilters) ([]RequestExportRow, error) {
	query := buildRequestPageQuery(filters, requestPageQueryOptions{
		limit:                    10001,
		includeContainerSessions: true,
	})
	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []RequestExportRow{}
	for rows.Next() {
		if len(items) == 10000 {
			return nil, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the request filters to at most 10000 requests.")
		}
		var item RequestExportRow
		if err := rows.Scan(item.scanTargets()...); err != nil {
			return nil, err
		}
		item.normalize()
		items = append(items, item)
	}
	return items, rows.Err()
}

const attemptColumns = `SELECT a.routing, a.id::text, a.ordinal::int, a.provider_id::text, p.name, a.provider_request_id,
        a.upstream_model, a.started_at, a.completed_at, a.status_code::int, a.error_class,
        a.committed, a.latency_ms::bigint, a.first_byte_ms::bigint, f.charge_status,
        f.usage_observed, f.usage_complete, f.input_tokens, f.output_tokens, f.cached_input_tokens,
        f.cache_write_input_tokens, f.cache_write_5m_input_tokens, f.cache_write_1h_input_tokens,
        f.audio_input_tokens, f.cached_audio_input_tokens, f.audio_output_tokens,
        f.image_input_tokens, f.cached_image_input_tokens, f.image_output_tokens,
        f.media_units::text, f.tool_calls::text, f.batch, f.pricing_components,
        f.estimated_cost::text, btrim(f.currency), f.unpriced,
        f.pricing_revision_id::text, f.commitment_weight::text,
        f.commitment_amount::text, f.commitment_period,
        f.discount_id::text, f.charge::text, f.rate_card_revision_id::text,a.guardrail_decisions,f.training_tokens,f.storage_byte_seconds::text,f.cache_token_seconds::text,f.container_sessions,f.invocation_count
    FROM olp.attempts a JOIN olp.providers p ON p.id = a.provider_id
    LEFT JOIN olp.attempt_usage_facts f ON f.request_id = a.request_id
        AND f.request_started_at = a.request_started_at AND f.attempt_ordinal = a.ordinal
    WHERE a.request_id = $1 AND a.request_started_at = $2 ORDER BY a.ordinal`

// GetRequest reads one request and its attempts. The request table is
// partitioned by start time, so the newest row for an identifier is the row.
// A missing request surfaces as pgx.ErrNoRows, which the HTTP layer renders as
// a 404.
func GetRequest(ctx context.Context, q database.Queryer, id string) (RequestDetail, error) {
	var detail RequestDetail
	err := q.QueryRow(ctx, `SELECT replace((SELECT NULLIF(value,'') FROM olp.settings WHERE key='trace_url_template'),
 '{trace_id}',encode(r.trace_id,'hex')), r.cache_lookup_reason, (cp.request_id IS NOT NULL AND cp.expires_at > now()), cp.expires_at, `+requestDetailProjection+`
 LEFT JOIN olp.request_captured_payloads cp ON cp.request_id = r.id
 WHERE r.id = $1 ORDER BY r.started_at DESC LIMIT 1`, id).
		Scan(append([]any{&detail.TraceURL, &detail.CacheLookupReason, &detail.LocalPayloadAvailable, &detail.LocalPayloadExpiresAt}, detail.RequestSummary.scanTargets()...)...)
	if err != nil {
		return RequestDetail{}, err
	}
	detail.RequestSummary.normalize()
	if detail.LocalPayloadExpiresAt != nil {
		expires := detail.LocalPayloadExpiresAt.UTC()
		detail.LocalPayloadExpiresAt = &expires
	}
	rows, err := q.Query(ctx, attemptColumns, detail.ID, detail.StartedAt)
	if err != nil {
		return RequestDetail{}, fmt.Errorf("read request attempts: %w", err)
	}
	defer rows.Close()
	detail.Attempts = []AttemptDetail{}
	for rows.Next() {
		var attempt AttemptDetail
		var routing []byte
		var attemptToolCalls *string
		if err = rows.Scan(&routing, &attempt.ID, &attempt.Ordinal, &attempt.ProviderID,
			&attempt.ProviderName, &attempt.ProviderRequestID, &attempt.UpstreamModel, &attempt.StartedAt, &attempt.CompletedAt,
			&attempt.StatusCode, &attempt.ErrorClass, &attempt.Committed, &attempt.LatencyMS,
			&attempt.FirstByteMS, &attempt.ChargeStatus, &attempt.UsageObserved,
			&attempt.UsageComplete, &attempt.InputTokens, &attempt.OutputTokens,
			&attempt.CachedInputTokens, &attempt.CacheWriteInputTokens,
			&attempt.CacheWrite5MInputTokens, &attempt.CacheWrite1HInputTokens,
			&attempt.AudioInputTokens, &attempt.CachedAudioInputTokens, &attempt.AudioOutputTokens,
			&attempt.ImageInputTokens, &attempt.CachedImageInputTokens, &attempt.ImageOutputTokens,
			&attempt.MediaUnits, &attemptToolCalls, &attempt.Batch, &attempt.PricingComponents,
			&attempt.EstimatedCost,
			&attempt.Currency, &attempt.Unpriced, &attempt.PricingRevisionID,
			&attempt.CommitmentWeight, &attempt.CommitmentAmount, &attempt.CommitmentPeriod,
			&attempt.DiscountID, &attempt.Charge, &attempt.RateCardRevisionID, &attempt.GuardrailDecisions, &attempt.TrainingTokens, &attempt.StorageByteSeconds, &attempt.CacheTokenSeconds, &attempt.ContainerSessions, &attempt.InvocationCount); err != nil {
			return RequestDetail{}, fmt.Errorf("read request attempts: %w", err)
		}
		if attemptToolCalls != nil {
			if err = json.Unmarshal([]byte(*attemptToolCalls), &attempt.ToolCalls); err != nil {
				return RequestDetail{}, fmt.Errorf("read request attempts: stored tool calls are invalid")
			}
		}
		if routing != nil {
			// Stored provenance is re-decoded rather than passed through, so a
			// damaged row cannot reach the console as a shape the contract
			// does not describe.
			var parsed usage.Routing
			if err = json.Unmarshal(routing, &parsed); err != nil {
				return RequestDetail{}, fmt.Errorf("read request attempts: stored routing is invalid")
			}
			attempt.Routing = &parsed
		}
		attempt.StartedAt = attempt.StartedAt.UTC()
		if attempt.CompletedAt != nil {
			completed := attempt.CompletedAt.UTC()
			attempt.CompletedAt = &completed
		}
		detail.Attempts = append(detail.Attempts, attempt)
	}
	if err = rows.Err(); err != nil {
		return RequestDetail{}, fmt.Errorf("read request attempts: %w", err)
	}
	feedback, err := ReadRequestFeedback(ctx, q, detail.ID, detail.StartedAt)
	if err != nil {
		return RequestDetail{}, err
	}
	detail.Feedback = feedback
	return detail, nil
}

// Validate refuses a filter set that cannot describe any request. An impossible
// window or an unknown operation is an error, not an empty page: the caller
// would otherwise read "no traffic" from a typo.
func (f RequestFilters) Validate() error {
	if f.StartedAfter != nil && f.StartedBefore != nil && !f.StartedBefore.After(*f.StartedAfter) {
		return problem.Fail(http.StatusBadRequest, "invalid_range", "Use a positive started_after to started_before range.")
	}
	if f.Operation != nil && !usage.ValidOperation(*f.Operation) {
		return problem.Fail(http.StatusBadRequest, "invalid_operation", "The operation filter is invalid.")
	}
	if f.StatusClass != nil {
		switch *f.StatusClass {
		case "errors", "2xx", "4xx", "5xx":
		default:
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a status_class of errors, 2xx, 4xx, or 5xx.")
		}
		if f.StatusCode != nil {
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use either status_code or status_class, not both.")
		}
	}
	if f.CacheResult != nil {
		switch *f.CacheResult {
		case "hit", "semantic-hit", "miss", "bypass", "any_hit":
		default:
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a cache_result of hit, semantic-hit, miss, bypass, or any_hit.")
		}
	}
	if len(f.TraceID) > 0 && len(f.TraceID) != 16 {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a 32-character hexadecimal trace_id.")
	}
	if f.FeedbackMin != nil && (math.IsNaN(*f.FeedbackMin) || math.IsInf(*f.FeedbackMin, 0) || *f.FeedbackMin < FeedbackMinValue || *f.FeedbackMin > FeedbackMaxValue) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a feedback_min value from -10 to 10.")
	}
	if f.FeedbackMax != nil && (math.IsNaN(*f.FeedbackMax) || math.IsInf(*f.FeedbackMax, 0) || *f.FeedbackMax < FeedbackMinValue || *f.FeedbackMax > FeedbackMaxValue) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a feedback_max value from -10 to 10.")
	}
	if f.FeedbackMin != nil && f.FeedbackMax != nil && *f.FeedbackMin > *f.FeedbackMax {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "feedback_min must be less than or equal to feedback_max.")
	}
	if f.HasFeedback != nil && !*f.HasFeedback && (f.FeedbackMin != nil || f.FeedbackMax != nil) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "has_feedback=false cannot be combined with feedback_min or feedback_max.")
	}
	if f.Search != nil {
		if utf8.RuneCountInString(*f.Search) > MaxPayloadSearchLength {
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "search must be at most 200 characters.")
		}
		if f.HasPayload != nil && !*f.HasPayload {
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "has_payload=false cannot be combined with search.")
		}
		if f.StartedAfter != nil && f.StartedBefore != nil && f.StartedBefore.Sub(*f.StartedAfter) > maxPayloadSearchWindow {
			return problem.Fail(http.StatusBadRequest, "invalid_range", "Payload search time window must be 31 days or less.")
		}
		hasBroadFilter := f.StatusCode != nil || f.StatusClass != nil || f.ErrorClass != nil ||
			f.CacheResult != nil || f.Operation != nil || f.ProviderID != nil || f.Model != nil ||
			f.HasFeedback != nil || f.FeedbackMin != nil || f.FeedbackMax != nil || f.GuardrailOutcome != nil
		hasSelectiveFilter := f.Route != nil || f.ProjectID != nil || f.APIKey != nil ||
			f.SessionID != nil || f.RequestID != nil || len(f.TraceID) > 0 || f.GuardrailID != nil
		hasBoundedWindow := f.StartedAfter != nil && f.StartedBefore != nil
		if hasBroadFilter && !hasSelectiveFilter && !hasBoundedWindow {
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "Combining search with broad filters requires a bounded started_after and started_before time window of at most 31 days.")
		}
	}
	if err := validateGuardrailFilter(f.GuardrailID, f.GuardrailOutcome, nil, nil); err != nil {
		return err
	}
	return validateAttributionFilters(f.AttributionKey, f.AttributionValue, f.Attributions, f.AttributionMatch, f.SessionID)
}

const (
	MaxPayloadSearchLength = 200
	maxPayloadSearchWindow = 31 * 24 * time.Hour
)

func ReadKeyProject(ctx context.Context, q database.Queryer, apiKeyID string) (*string, error) {
	var project *string
	err := q.QueryRow(ctx, "SELECT project_id::text FROM olp.api_keys WHERE id=$1", apiKeyID).Scan(&project)
	return project, err
}
