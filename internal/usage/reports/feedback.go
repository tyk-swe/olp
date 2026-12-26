package reports

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const (
	FeedbackMinValue         = -10.0
	FeedbackMaxValue         = 10.0
	FeedbackMinWeight        = 0.0
	FeedbackMaxWeight        = 1.0
	FeedbackDefaultWeight    = 1.0
	FeedbackDefaultSource    = "api"
	FeedbackMaxSourceLength  = 64
	FeedbackMaxMetadataBytes = 8192
)

// FeedbackEntry is one persisted weighted feedback score attached to a request.
type FeedbackEntry struct {
	ID        string          `json:"id"`
	RequestID string          `json:"request_id"`
	TraceID   *string         `json:"trace_id,omitempty"`
	Value     float64         `json:"value"`
	Weight    float64         `json:"weight"`
	Source    string          `json:"source"`
	Metadata  json.RawMessage `json:"metadata"`
	CreatedBy *string         `json:"created_by,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// CreateFeedbackInput holds unvalidated feedback submission parameters.
type CreateFeedbackInput struct {
	Value    *float64
	Weight   *float64
	Source   *string
	Metadata json.RawMessage
}

// ValidatedFeedback holds normalized feedback values ready for persistence.
type ValidatedFeedback struct {
	Value    float64
	Weight   float64
	Source   string
	Metadata json.RawMessage
}

// Validate checks bounds on value, weight, source, and metadata.
func (in CreateFeedbackInput) Validate() (ValidatedFeedback, error) {
	if in.Value == nil || math.IsNaN(*in.Value) || math.IsInf(*in.Value, 0) {
		return ValidatedFeedback{}, problem.Fail(http.StatusBadRequest, "invalid_feedback", "Provide a numeric value from -10 to 10.")
	}
	if *in.Value < FeedbackMinValue || *in.Value > FeedbackMaxValue {
		return ValidatedFeedback{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback value must be between -10 and 10.")
	}
	weight := FeedbackDefaultWeight
	if in.Weight != nil {
		if math.IsNaN(*in.Weight) || math.IsInf(*in.Weight, 0) || *in.Weight < FeedbackMinWeight || *in.Weight > FeedbackMaxWeight {
			return ValidatedFeedback{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback weight must be between 0 and 1.")
		}
		weight = *in.Weight
	}
	source := FeedbackDefaultSource
	if in.Source != nil {
		trimmed := strings.TrimSpace(*in.Source)
		if trimmed != "" {
			if utf8.RuneCountInString(trimmed) > FeedbackMaxSourceLength || strings.ContainsFunc(trimmed, unicode.IsControl) {
				return ValidatedFeedback{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback source must be 1 to 64 printable characters.")
			}
			source = trimmed
		}
	}
	metadata := json.RawMessage(`{}`)
	if trimmedMeta := bytes.TrimSpace(in.Metadata); len(trimmedMeta) > 0 && !bytes.Equal(trimmedMeta, []byte("null")) {
		var obj map[string]any
		if err := json.Unmarshal(trimmedMeta, &obj); err != nil || obj == nil {
			return ValidatedFeedback{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback metadata must be a JSON object.")
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmedMeta); err != nil {
			return ValidatedFeedback{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback metadata must be valid JSON.")
		}
		if compacted.Len() > FeedbackMaxMetadataBytes {
			return ValidatedFeedback{}, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback metadata must be at most 8192 bytes.")
		}
		metadata = compacted.Bytes()
	}
	return ValidatedFeedback{
		Value:    *in.Value,
		Weight:   weight,
		Source:   source,
		Metadata: metadata,
	}, nil
}

// FeedbackTarget identifies the persisted request row to attach feedback to.
type FeedbackTarget struct {
	RequestID string
	StartedAt time.Time
	APIKeyID  *string
	TraceID   []byte
}

// LookupRequestByID resolves the newest partitioned request row for requestID.
func LookupRequestByID(ctx context.Context, q database.Queryer, requestID string) (FeedbackTarget, error) {
	var target FeedbackTarget
	err := q.QueryRow(ctx,
		`SELECT id::text, started_at, api_key_id::text, trace_id
		   FROM olp.requests
		  WHERE id = $1
		  ORDER BY started_at DESC
		  LIMIT 1`,
		requestID,
	).Scan(&target.RequestID, &target.StartedAt, &target.APIKeyID, &target.TraceID)
	if err != nil {
		return FeedbackTarget{}, err
	}
	target.StartedAt = target.StartedAt.UTC()
	return target, nil
}

// LookupRequestByTraceID resolves the newest authorized request row for traceID.
func LookupRequestByTraceID(ctx context.Context, q database.Queryer, traceID []byte, projects ProjectScope) (FeedbackTarget, error) {
	var query filterQuery
	query.push(`SELECT r.id::text, r.started_at, r.api_key_id::text, r.trace_id
		FROM olp.requests r
		WHERE r.trace_id = ` + query.bind(traceID))
	if !projects.all {
		query.push(" AND r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(" + query.bind(projects.ids) + "::uuid[]))")
	}
	query.push(" ORDER BY r.started_at DESC, r.id DESC LIMIT 1")
	var target FeedbackTarget
	err := q.QueryRow(ctx, query.sql(), query.args...).Scan(&target.RequestID, &target.StartedAt, &target.APIKeyID, &target.TraceID)
	if err != nil {
		return FeedbackTarget{}, err
	}
	target.StartedAt = target.StartedAt.UTC()
	return target, nil
}

// InsertFeedback persists a validated feedback entry for target.
func InsertFeedback(ctx context.Context, q database.Queryer, target FeedbackTarget, fb ValidatedFeedback, createdBy *string) (FeedbackEntry, error) {
	id := ids.New()
	var entry FeedbackEntry
	var rawMeta []byte
	err := q.QueryRow(ctx,
		`INSERT INTO olp.request_feedback (id, request_id, request_started_at, trace_id, value, weight, source, metadata, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)
		 RETURNING id::text, request_id::text, encode(trace_id, 'hex'), value, weight, source, metadata, created_by::text, created_at`,
		id, target.RequestID, target.StartedAt, target.TraceID, fb.Value, fb.Weight, fb.Source, string(fb.Metadata), createdBy,
	).Scan(&entry.ID, &entry.RequestID, &entry.TraceID, &entry.Value, &entry.Weight, &entry.Source, &rawMeta, &entry.CreatedBy, &entry.CreatedAt)
	if err != nil {
		return FeedbackEntry{}, fmt.Errorf("insert request feedback: %w", err)
	}
	if len(rawMeta) == 0 {
		entry.Metadata = json.RawMessage(`{}`)
	} else {
		entry.Metadata = json.RawMessage(rawMeta)
	}
	entry.CreatedAt = entry.CreatedAt.UTC()
	return entry, nil
}

// ReadRequestFeedback loads all feedback entries for one request, newest first.
func ReadRequestFeedback(ctx context.Context, q database.Queryer, requestID string, startedAt time.Time) ([]FeedbackEntry, error) {
	rows, err := q.Query(ctx,
		`SELECT id::text, request_id::text, encode(trace_id, 'hex'), value, weight, source, metadata, created_by::text, created_at
		   FROM olp.request_feedback
		  WHERE request_id = $1 AND request_started_at = $2
		  ORDER BY created_at DESC, id DESC`,
		requestID, startedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("read request feedback: %w", err)
	}
	defer rows.Close()
	entries := []FeedbackEntry{}
	for rows.Next() {
		var entry FeedbackEntry
		var rawMeta []byte
		if err := rows.Scan(&entry.ID, &entry.RequestID, &entry.TraceID, &entry.Value, &entry.Weight, &entry.Source, &rawMeta, &entry.CreatedBy, &entry.CreatedAt); err != nil {
			return nil, fmt.Errorf("read request feedback: %w", err)
		}
		if len(rawMeta) == 0 {
			entry.Metadata = json.RawMessage(`{}`)
		} else {
			entry.Metadata = json.RawMessage(rawMeta)
		}
		entry.CreatedAt = entry.CreatedAt.UTC()
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read request feedback: %w", err)
	}
	return entries, nil
}
