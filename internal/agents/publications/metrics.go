package publications

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type PromptRevisionMetrics struct {
	RevisionID    string   `json:"revision_id"`
	Label         string   `json:"label"`
	Requests      int64    `json:"requests"`
	Errors        int64    `json:"errors"`
	ErrorRate     float64  `json:"error_rate"`
	MeanLatencyMS *float64 `json:"mean_latency_ms"`
	P95LatencyMS  *float64 `json:"p95_latency_ms"`
	InputTokens   int64    `json:"input_tokens"`
	OutputTokens  int64    `json:"output_tokens"`
	EstimatedCost string   `json:"estimated_cost"`
}

type PromptMetricsReport struct {
	PublicationID string                  `json:"publication_id"`
	Start         time.Time               `json:"start"`
	End           time.Time               `json:"end"`
	Items         []PromptRevisionMetrics `json:"items"`
}

func (s *Server) metrics(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "publication_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := Load(r.Context(), s.access.Pool, id, "prompt", false)
	if err != nil {
		return httpkit.Reply{}, mapConflict(err)
	}
	if err := p.Project(&d.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	end := time.Now().UTC()
	start := end.Add(-7 * 24 * time.Hour)
	q := r.URL.Query()
	if raw := q.Get("start"); raw != "" {
		parsed, parseErr := time.Parse(time.RFC3339, raw)
		if parseErr != nil {
			return httpkit.Reply{}, problem.Invalid("start", "Use an RFC3339 timestamp for start.")
		}
		start = parsed.UTC()
	}
	if raw := q.Get("end"); raw != "" {
		parsed, parseErr := time.Parse(time.RFC3339, raw)
		if parseErr != nil {
			return httpkit.Reply{}, problem.Invalid("end", "Use an RFC3339 timestamp for end.")
		}
		end = parsed.UTC()
	}
	if !end.After(start) {
		return httpkit.Reply{}, problem.Invalid("end", "end must be after start.")
	}
	label := q.Get("label")
	if label != "" && label != "production" && label != "staging" {
		return httpkit.Reply{}, problem.Invalid("label", "Use production or staging.")
	}
	report, err := LoadPromptMetrics(r.Context(), s.access.Pool, d.ID, start, end, label)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(report), nil
}

func LoadPromptMetrics(ctx context.Context, q database.Queryer, publicationID string, start, end time.Time, label string) (PromptMetricsReport, error) {
	report := PromptMetricsReport{
		PublicationID: publicationID,
		Start:         start,
		End:           end,
		Items:         []PromptRevisionMetrics{},
	}
	rows, err := q.Query(ctx, `
		SELECT
			COALESCE(a.routing->'prompt'->>'revision_id', '') AS revision_id,
			COALESCE(a.routing->'prompt'->>'label', '') AS label,
			count(*)::bigint AS requests,
			count(*) FILTER (WHERE a.status_code IS NULL OR a.status_code >= 400)::bigint AS errors,
			avg(a.latency_ms)::float8 AS mean_latency_ms,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY a.latency_ms)::float8 AS p95_latency_ms,
			COALESCE(sum(f.input_tokens), 0)::bigint AS input_tokens,
			COALESCE(sum(f.output_tokens), 0)::bigint AS output_tokens,
			COALESCE(sum(f.estimated_cost), 0)::text AS estimated_cost
		FROM olp.attempts a
		LEFT JOIN olp.attempt_usage_facts f ON f.attempt_id = a.id
		WHERE a.routing->'prompt'->>'id' = $1
		  AND a.started_at >= $2
		  AND a.started_at < $3
		  AND ($4 = '' OR COALESCE(a.routing->'prompt'->>'label', '') = $4)
		GROUP BY 1, 2
		ORDER BY requests DESC, revision_id ASC`,
		publicationID, start, end, label,
	)
	if err != nil {
		return report, err
	}
	defer rows.Close()
	for rows.Next() {
		var item PromptRevisionMetrics
		if err := rows.Scan(
			&item.RevisionID,
			&item.Label,
			&item.Requests,
			&item.Errors,
			&item.MeanLatencyMS,
			&item.P95LatencyMS,
			&item.InputTokens,
			&item.OutputTokens,
			&item.EstimatedCost,
		); err != nil {
			return report, err
		}
		if item.Requests > 0 {
			item.ErrorRate = float64(item.Errors) / float64(item.Requests)
		}
		report.Items = append(report.Items, item)
	}
	return report, rows.Err()
}
