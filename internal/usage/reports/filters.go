package reports

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage"
)

// AttributionFilter matches one attribution tag key and optional value.
type AttributionFilter struct {
	Key   string
	Value *string
}

const (
	AttributionMatchAll   = "all"
	AttributionMatchAny   = "any"
	MaxAttributionFilters = 8
)

// Filters select the slice of usage a report covers. Start is inclusive and
// End exclusive, so adjacent ranges tile without double counting.
type Filters struct {
	Start, End       time.Time
	Route            *string
	ProviderID       *string
	Model            *string
	APIKey           *string
	Operation        *string
	AttributionKey   *string
	AttributionValue *string
	Attributions     []AttributionFilter
	AttributionMatch string
	SessionID        *string
	Projects         ProjectScope
	providerIDs      []string
}

func (f Filters) withRange(start, end time.Time) Filters {
	return Filters{
		Start: start, End: end,
		Route: f.Route, ProviderID: f.ProviderID, Model: f.Model,
		APIKey: f.APIKey, Operation: f.Operation, Projects: f.Projects,
		AttributionKey: f.AttributionKey, AttributionValue: f.AttributionValue,
		Attributions: f.Attributions, AttributionMatch: f.AttributionMatch,
		SessionID:   f.SessionID,
		providerIDs: f.providerIDs,
	}
}

// filterQuery assembles one parameterised statement. Filters are optional and
// vary per request, so the text is built alongside its arguments and every
// value is bound; nothing a caller supplies is ever concatenated into SQL.
type filterQuery struct {
	text strings.Builder
	args []any
}

func (q *filterQuery) push(sql string) { q.text.WriteString(sql) }

// bind records one argument and returns its placeholder.
func (q *filterQuery) bind(value any) string {
	q.args = append(q.args, value)
	return "$" + strconv.Itoa(len(q.args))
}

// pushBind appends a fragment followed by the placeholder for one value.
func (q *filterQuery) pushBind(sql string, value any) { q.push(sql + q.bind(value)) }

func (q *filterQuery) sql() string { return q.text.String() }

// countScope names which of the fact table's request-count flags a report must
// use. A request that failed over to a second provider counts once per request,
// once per provider, once per model, and once per provider/model target, so the
// filters in force decide which of those counts answers the question asked.
type countScope struct{ count, unpriced, incomplete, hourlyCount, hourlyUnpriced, hourlyIncomplete string }

func scopeFor(f Filters) countScope {
	switch {
	case f.ProviderID != nil && f.Model != nil:
		return scopeTarget
	case f.ProviderID != nil:
		return scopeProvider
	case f.Model != nil:
		return scopeModel
	default:
		return scopeRequest
	}
}

func (f Filters) Validate() error {
	if !f.End.After(f.Start) || f.End.Sub(f.Start) > maxUsageRangeDays*24*time.Hour {
		return problem.Fail(http.StatusBadRequest, "invalid_range",
			"Use a positive usage range no longer than 366 days.")
	}
	if f.Operation != nil && !usage.ValidOperation(*f.Operation) {
		return problem.Fail(http.StatusBadRequest, "invalid_operation", "The operation filter is invalid.")
	}
	return validateAttributionFilters(f.AttributionKey, f.AttributionValue, f.Attributions, f.AttributionMatch, f.SessionID)
}

func (f Filters) attributionBreakdownKey() *string {
	if f.AttributionKey != nil {
		return f.AttributionKey
	}
	if len(f.Attributions) == 1 {
		key := f.Attributions[0].Key
		return &key
	}
	return nil
}

func validateAttributionFilter(key, value *string) error {
	if value != nil && key == nil {
		return problem.Fail(http.StatusBadRequest, "invalid_filter",
			"The attribution_value filter requires attribution_key.")
	}
	if key != nil && !attribution.ValidKey(*key) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution_key filter is invalid.")
	}
	if value != nil && !attribution.ValidValue(*value) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution_value filter is invalid.")
	}
	return nil
}

func validateAttributionFilters(key, value *string, attrs []AttributionFilter, match string, sessionID *string) error {
	if err := validateAttributionFilter(key, value); err != nil {
		return err
	}
	if match != "" && match != AttributionMatchAll && match != AttributionMatchAny {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use an attribution_match of all or any.")
	}
	if len(attrs) > MaxAttributionFilters {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "Use at most 8 attribution filters per query.")
	}
	for _, attr := range attrs {
		if !attribution.ValidKey(attr.Key) {
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution filter key is invalid.")
		}
		if attr.Value != nil && !attribution.ValidValue(*attr.Value) {
			return problem.Fail(http.StatusBadRequest, "invalid_filter", "The attribution filter value is invalid.")
		}
	}
	if sessionID != nil && !attribution.ValidValue(*sessionID) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "The session_id filter is invalid.")
	}
	return nil
}

func effectiveAttributions(key, value *string, attrs []AttributionFilter) []AttributionFilter {
	if len(attrs) > 0 {
		return attrs
	}
	if key != nil {
		return []AttributionFilter{{Key: *key, Value: value}}
	}
	return nil
}

func appendAttributionPredicate(q *filterQuery, column, key string, value *string) {
	if key == "session" {
		if value != nil {
			q.push("(" + column + " ? 'session' AND " + column + "->>'session' = " + q.bind(*value) + ")")
		} else {
			q.push(column + " ? 'session'")
		}
		return
	}
	if value != nil {
		q.push("(" + column + " ? " + q.bind(key) + " AND " + column + "->>" + q.bind(key) + " = " + q.bind(*value) + ")")
	} else {
		q.push(column + " ? " + q.bind(key))
	}
}

func appendAttributionAndPredicate(q *filterQuery, column, key string, value *string) {
	if key == "session" {
		q.push(" AND " + column + " ? 'session'")
		if value != nil {
			q.push(" AND " + column + "->>'session' = " + q.bind(*value))
		}
		return
	}
	q.pushBind(" AND "+column+" ? ", key)
	if value != nil {
		q.push(" AND " + column + "->>" + q.bind(key) + " = " + q.bind(*value))
	}
}

func appendAttributionFilters(q *filterQuery, column string, key, value *string, attrs []AttributionFilter, match string, sessionID *string) {
	preds := effectiveAttributions(key, value, attrs)
	if len(preds) > 0 {
		if match == AttributionMatchAny && len(preds) > 1 {
			q.push(" AND (")
			for i, p := range preds {
				if i > 0 {
					q.push(" OR ")
				}
				appendAttributionPredicate(q, column, p.Key, p.Value)
			}
			q.push(")")
		} else {
			for _, p := range preds {
				appendAttributionAndPredicate(q, column, p.Key, p.Value)
			}
		}
	}
	if sessionID != nil {
		appendAttributionAndPredicate(q, column, "session", sessionID)
	}
}

// dimensions appends the dimension filters, which are spelled identically in
// the fact table, the hourly rollup and the boundary probe.
func (f Filters) dimensions(q *filterQuery) {
	f.dimensionFilters(q, "", "")
}

// dimensionFilters appends the dimension predicates, qualifying columns with
// the request and attempt table prefixes of the statement being built.
func (f Filters) dimensionFilters(q *filterQuery, request, attempt string) {
	if !f.Projects.all {
		q.push(" AND " + request + "api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(" + q.bind(f.Projects.ids) + "::uuid[]))")
	}
	if f.Route != nil {
		q.pushBind(" AND "+request+"route_slug = ", *f.Route)
	}
	if f.ProviderID != nil {
		q.pushBind(" AND "+attempt+"provider_id = ", *f.ProviderID)
	}
	if len(f.providerIDs) > 0 {
		q.push(" AND " + attempt + "provider_id = ANY(" + q.bind(f.providerIDs) + "::uuid[])")
	}
	if f.Model != nil {
		q.pushBind(" AND "+attempt+"upstream_model = ", *f.Model)
	}
	if f.APIKey != nil {
		q.pushBind(" AND "+request+"api_key_id = ", *f.APIKey)
	}
	if f.Operation != nil {
		q.pushBind(" AND "+request+"operation = ", *f.Operation)
	}
	f.attributionFilter(q, request+"attribution")
}

func (f Filters) attributionFilter(q *filterQuery, column string) {
	appendAttributionFilters(q, column, f.AttributionKey, f.AttributionValue, f.Attributions, f.AttributionMatch, f.SessionID)
}

// estimatePaired selects the fact rows whose estimation error is knowable: an
// attempt that had an estimate and whose provider reported its input. An
// attempt that failed before reporting, or was never estimated, says nothing
// about how close the estimate was and must not dilute it.
const EstimatePaired = "usage_observed AND input_tokens IS NOT NULL AND estimated_input_tokens IS NOT NULL"

// usageRows opens the statement with the CTE both sources feed. Live facts are
// filtered on the exact range; retained hourly rows are included only where a
// whole bucket lies inside it, so no aggregate is ever cut in half.
func (f Filters) usageRows(q *filterQuery, scope countScope) {
	q.push("WITH live_facts AS NOT MATERIALIZED (SELECT attempt_id, observed_at, route_slug, provider_id, upstream_model," +
		" api_key_id, operation, surface, attribution, end_user_digest, model_family, estimate_provenance," +
		" CASE WHEN " + scope.count + " THEN 1 ELSE 0 END::bigint AS request_count," +
		" input_tokens::numeric, output_tokens::numeric, cached_input_tokens::numeric," +
		" cache_write_input_tokens::numeric, cache_write_5m_input_tokens::numeric, cache_write_1h_input_tokens::numeric," +
		" audio_input_tokens::numeric, cached_audio_input_tokens::numeric, audio_output_tokens::numeric," +
		" image_input_tokens::numeric, cached_image_input_tokens::numeric, image_output_tokens::numeric," +
		" training_tokens::numeric, storage_byte_seconds, cache_token_seconds, container_sessions," +
		" media_units, estimated_cost, charge," +
		" CASE WHEN charge_status <> 'not_billable' AND charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempt_count," +
		" CASE WHEN " + scope.unpriced + " THEN 1 ELSE 0 END::bigint AS unpriced_count," +
		" CASE WHEN " + scope.incomplete + " THEN 1 ELSE 0 END::bigint AS incomplete_count," +
		" currency::text AS currency," +
		" CASE WHEN " + EstimatePaired + " THEN estimated_input_tokens END::numeric AS estimated_input_tokens," +
		" CASE WHEN " + EstimatePaired + " THEN input_tokens END::numeric AS estimate_reported_input_tokens," +
		" CASE WHEN " + EstimatePaired + " THEN 1 END::bigint AS estimate_attempt_count," +
		" commitment_weight," +
		// Reconciliation attributes spend only to operator-cost rows: caller
		// credentials bill the caller and budget-exempt attempts sit outside
		// what the provider invoices for.
		" budget_exempt, caller_credential," +
		" CASE WHEN NOT response_cache AND charge_status <> 'not_billable' AND usage_complete AND estimated_cost IS NOT NULL" +
		" THEN 1 ELSE 0 END::bigint AS reconcil_priced_attempts," +
		" CASE WHEN NOT response_cache AND charge_status <> 'not_billable' AND unpriced" +
		" THEN 1 ELSE 0 END::bigint AS reconcil_unpriced_attempts," +
		" CASE WHEN NOT response_cache AND charge_status <> 'not_billable' AND NOT usage_complete" +
		" THEN 1 ELSE 0 END::bigint AS reconcil_incomplete_attempts," +
		" CASE WHEN NOT response_cache AND charge_status <> 'not_billable' AND (caller_credential OR budget_exempt)" +
		" THEN 1 ELSE 0 END::bigint AS reconcil_caller_attempts" +
		" FROM olp.attempt_usage_facts WHERE true")
	q.pushBind(" AND observed_at >= ", f.Start)
	q.pushBind(" AND observed_at < ", f.End)
	f.dimensions(q)
	q.push("), hourly AS NOT MATERIALIZED (SELECT ctid AS hourly_id, * FROM olp.attempt_usage_hourly")
	start, end := q.bind(ceilHour(f.Start)), q.bind(f.End)
	q.push(" WHERE bucket >= " + start + " AND bucket <= " + end + "::timestamptz - interval '1 hour'")
	f.dimensions(q)
	// Delegation and budget boundaries can split one reporting group into
	// multiple hourly rows. Attach each attempt's share to just one of them.
	q.push(`), matches AS (
		SELECT u.attempt_id, u.period_id, NULL::tid AS hourly_id
		FROM live_facts JOIN olp.commitment_usage u USING (attempt_id)
		UNION ALL
		SELECT u.attempt_id, u.period_id, MIN(h.hourly_id) AS hourly_id
		FROM olp.commitment_usage u JOIN hourly h
		  ON h.bucket = date_trunc('hour', u.observed_at, 'UTC')
		 AND h.provider_id::text = u.payload->>'provider_id'
		 AND h.route_slug = u.payload->>'route_slug'
		 AND h.upstream_model = u.payload->>'upstream_model'
		 AND h.operation = u.payload->>'operation'
		 AND h.surface = u.payload->>'surface'
		 AND COALESCE(h.api_key_id::text, '') = COALESCE(u.payload->>'api_key_id', '')
		 AND COALESCE(h.budget_group_id::text, '') = COALESCE(u.payload->>'budget_group_id', '')
		 AND h.attribution = u.payload->'attribution'
		 AND h.end_user_digest = u.payload->>'end_user_digest'
		 AND h.model_family = u.payload->>'model_family'
		 AND h.estimate_provenance = u.payload->>'estimate_provenance'
		 AND h.budget_exempt = (u.payload->>'budget_exempt')::boolean
		 AND h.caller_credential = COALESCE((u.payload->>'caller_credential')::boolean, false)
		 AND h.commitment_amount IS NOT DISTINCT FROM (u.payload->>'commitment_amount')::numeric
		 AND h.commitment_period IS NOT DISTINCT FROM u.payload->>'commitment_period'
		WHERE u.observed_at >= ` + start + ` AND u.observed_at < ` + end + `
		GROUP BY u.attempt_id
		HAVING NOT EXISTS (SELECT 1 FROM olp.attempt_usage_facts f WHERE f.attempt_id = u.attempt_id)
	), weights AS (
		SELECT u.attempt_id, u.weight, p.amount,
		       SUM(u.weight) OVER (PARTITION BY u.period_id) AS total_weight,
		       SUM(u.weight) OVER (PARTITION BY u.period_id ORDER BY u.observed_at, u.attempt_id ROWS UNBOUNDED PRECEDING) AS running_weight
		FROM olp.commitment_usage u JOIN olp.commitment_periods p ON p.id = u.period_id
		WHERE u.eligible AND u.period_id IN (SELECT period_id FROM matches)
	), allocations AS (
		SELECT m.attempt_id, m.hourly_id,
		       CASE WHEN w.total_weight > 0 THEN
		         round(w.amount * w.running_weight / w.total_weight, 12) -
		         round(w.amount * (w.running_weight - w.weight) / w.total_weight, 12)
		       ELSE 0 END AS allocated_cost
		FROM matches m LEFT JOIN weights w USING (attempt_id)
	), report_rows AS (
		SELECT f.*, a.allocated_cost AS allocated_commitment
		FROM live_facts f LEFT JOIN allocations a ON a.hourly_id IS NULL AND a.attempt_id = f.attempt_id`)
	q.push(" UNION ALL SELECT NULL::uuid, bucket AS observed_at, route_slug, provider_id, upstream_model," +
		" api_key_id, operation, surface, attribution, end_user_digest, model_family, estimate_provenance, " +
		scope.hourlyCount + ", input_tokens, output_tokens," +
		" cached_input_tokens, cache_write_input_tokens, cache_write_5m_input_tokens," +
		" cache_write_1h_input_tokens," +
		" audio_input_tokens, cached_audio_input_tokens, audio_output_tokens," +
		" image_input_tokens, cached_image_input_tokens, image_output_tokens," +
		" training_tokens,storage_byte_seconds,cache_token_seconds,container_sessions,media_units, estimated_cost, charge, uncharged_attempt_count, " + scope.hourlyUnpriced + ", " +
		scope.hourlyIncomplete + ", currency::text AS currency, estimated_input_tokens," +
		" estimate_reported_input_tokens, estimate_attempt_count, commitment_weight, budget_exempt, caller_credential," +
		" GREATEST(0::bigint, provider_request_count - provider_cache_hit_count - provider_unpriced_count - provider_incomplete_count)," +
		" unpriced_attempt_count, provider_incomplete_count," +
		" reconcil_caller_attempts," +
		" a.allocated_cost FROM hourly LEFT JOIN (" +
		" SELECT hourly_id, SUM(allocated_cost) AS allocated_cost FROM allocations" +
		" WHERE hourly_id IS NOT NULL GROUP BY hourly_id) a USING (hourly_id))")
}

var (
	scopeRequest = countScope{"request_counted", "request_unpriced_counted", "request_incomplete_counted",
		"request_count", "request_unpriced_count", "request_incomplete_count"}
	scopeProvider = countScope{"provider_request_counted", "provider_unpriced_counted", "provider_incomplete_counted",
		"provider_request_count", "provider_unpriced_count", "provider_incomplete_count"}
	scopeModel = countScope{"model_request_counted", "model_unpriced_counted", "model_incomplete_counted",
		"model_request_count", "model_unpriced_count", "model_incomplete_count"}
	scopeTarget = countScope{"target_request_counted", "target_unpriced_counted", "target_incomplete_counted",
		"target_request_count", "target_unpriced_count", "target_incomplete_count"}
)
