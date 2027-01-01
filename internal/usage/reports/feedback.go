package reports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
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

// UpdateFeedbackInput holds unvalidated feedback mutation parameters.
type UpdateFeedbackInput struct {
	Value    *float64
	Weight   *float64
	Source   *string
	Metadata json.RawMessage
}

// HasAnyField reports whether at least one mutable feedback field was provided.
func (in UpdateFeedbackInput) HasAnyField() bool {
	return in.Value != nil || in.Weight != nil || in.Source != nil || len(bytes.TrimSpace(in.Metadata)) > 0
}

// ValidatedFeedback holds normalized feedback values ready for persistence.
type ValidatedFeedback struct {
	Value    float64
	Weight   float64
	Source   string
	Metadata json.RawMessage
}

func validateFeedbackValue(v *float64) (float64, error) {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return 0, problem.Fail(http.StatusBadRequest, "invalid_feedback", "Provide a numeric value from -10 to 10.")
	}
	if *v < FeedbackMinValue || *v > FeedbackMaxValue {
		return 0, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback value must be between -10 and 10.")
	}
	return *v, nil
}

func validateFeedbackWeight(w float64) (float64, error) {
	if math.IsNaN(w) || math.IsInf(w, 0) || w < FeedbackMinWeight || w > FeedbackMaxWeight {
		return 0, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback weight must be between 0 and 1.")
	}
	return w, nil
}

func validateFeedbackSource(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > FeedbackMaxSourceLength || strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback source must be 1 to 64 printable characters.")
	}
	return trimmed, nil
}

func validateFeedbackMetadata(raw json.RawMessage) (json.RawMessage, error) {
	trimmedMeta := bytes.TrimSpace(raw)
	if len(trimmedMeta) == 0 || bytes.Equal(trimmedMeta, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmedMeta, &obj); err != nil || obj == nil {
		return nil, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback metadata must be a JSON object.")
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmedMeta); err != nil {
		return nil, problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback metadata must be valid JSON.")
	}
	if compacted.Len() > FeedbackMaxMetadataBytes {
		return nil, errFeedbackMetadataTooLarge()
	}
	return compacted.Bytes(), nil
}

func errFeedbackMetadataTooLarge() error {
	return problem.Fail(http.StatusUnprocessableEntity, "invalid_feedback", "Feedback metadata must be at most 8192 bytes.")
}

// feedbackWriteError reports the database's metadata limit, which measures the
// jsonb text form and so is stricter than the compact-JSON check, as invalid input.
func feedbackWriteError(op string, err error) error {
	if database.IsCheckViolation(err, "request_feedback_metadata_check") {
		return errFeedbackMetadataTooLarge()
	}
	return fmt.Errorf("%s request feedback: %w", op, err)
}

// Validate checks bounds on value, weight, source, and metadata.
func (in CreateFeedbackInput) Validate() (ValidatedFeedback, error) {
	value, err := validateFeedbackValue(in.Value)
	if err != nil {
		return ValidatedFeedback{}, err
	}
	weight := FeedbackDefaultWeight
	if in.Weight != nil {
		weight, err = validateFeedbackWeight(*in.Weight)
		if err != nil {
			return ValidatedFeedback{}, err
		}
	}
	source := FeedbackDefaultSource
	if in.Source != nil {
		if strings.TrimSpace(*in.Source) != "" {
			source, err = validateFeedbackSource(*in.Source)
			if err != nil {
				return ValidatedFeedback{}, err
			}
		}
	}
	metadata, err := validateFeedbackMetadata(in.Metadata)
	if err != nil {
		return ValidatedFeedback{}, err
	}
	return ValidatedFeedback{
		Value:    value,
		Weight:   weight,
		Source:   source,
		Metadata: metadata,
	}, nil
}

// Validate checks bounds on provided fields and preserves omitted fields from existing.
func (in UpdateFeedbackInput) Validate(existing FeedbackEntry) (ValidatedFeedback, error) {
	if !in.HasAnyField() {
		return ValidatedFeedback{}, problem.Fail(http.StatusBadRequest, "invalid_feedback", "Provide at least one feedback field to update.")
	}
	value := existing.Value
	if in.Value != nil {
		var err error
		value, err = validateFeedbackValue(in.Value)
		if err != nil {
			return ValidatedFeedback{}, err
		}
	}
	weight := existing.Weight
	if in.Weight != nil {
		var err error
		weight, err = validateFeedbackWeight(*in.Weight)
		if err != nil {
			return ValidatedFeedback{}, err
		}
	}
	source := existing.Source
	if in.Source != nil {
		var err error
		source, err = validateFeedbackSource(*in.Source)
		if err != nil {
			return ValidatedFeedback{}, err
		}
	}
	metadata := existing.Metadata
	if len(bytes.TrimSpace(metadata)) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	if len(bytes.TrimSpace(in.Metadata)) > 0 {
		var err error
		metadata, err = validateFeedbackMetadata(in.Metadata)
		if err != nil {
			return ValidatedFeedback{}, err
		}
	}
	return ValidatedFeedback{
		Value:    value,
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
		return FeedbackEntry{}, feedbackWriteError("insert", err)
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

// FeedbackRecord pairs a persisted feedback entry with its parent request's API key ID
// so callers can authorize project-scoped mutations.
type FeedbackRecord struct {
	Entry    FeedbackEntry
	APIKeyID *string
}

// LookupFeedbackByID loads one feedback entry and its owning request's api_key_id,
// locking the feedback row for update when called inside a transaction.
func LookupFeedbackByID(ctx context.Context, q database.Queryer, feedbackID string) (FeedbackRecord, error) {
	var rec FeedbackRecord
	var rawMeta []byte
	err := q.QueryRow(ctx,
		`SELECT rf.id::text, rf.request_id::text, encode(rf.trace_id, 'hex'), rf.value, rf.weight, rf.source, rf.metadata, rf.created_by::text, rf.created_at, r.api_key_id::text
		   FROM olp.request_feedback rf
		   JOIN olp.requests r ON r.id = rf.request_id AND r.started_at = rf.request_started_at
		  WHERE rf.id = $1
		  FOR UPDATE OF rf`,
		feedbackID,
	).Scan(
		&rec.Entry.ID,
		&rec.Entry.RequestID,
		&rec.Entry.TraceID,
		&rec.Entry.Value,
		&rec.Entry.Weight,
		&rec.Entry.Source,
		&rawMeta,
		&rec.Entry.CreatedBy,
		&rec.Entry.CreatedAt,
		&rec.APIKeyID,
	)
	if err != nil {
		return FeedbackRecord{}, err
	}
	if len(rawMeta) == 0 {
		rec.Entry.Metadata = json.RawMessage(`{}`)
	} else {
		rec.Entry.Metadata = json.RawMessage(rawMeta)
	}
	rec.Entry.CreatedAt = rec.Entry.CreatedAt.UTC()
	return rec, nil
}

// UpdateFeedback updates value, weight, source, and metadata on an existing feedback row in place.
func UpdateFeedback(ctx context.Context, q database.Queryer, feedbackID string, fb ValidatedFeedback) (FeedbackEntry, error) {
	var entry FeedbackEntry
	var rawMeta []byte
	err := q.QueryRow(ctx,
		`UPDATE olp.request_feedback
		    SET value = $2, weight = $3, source = $4, metadata = $5::jsonb
		  WHERE id = $1
		  RETURNING id::text, request_id::text, encode(trace_id, 'hex'), value, weight, source, metadata, created_by::text, created_at`,
		feedbackID, fb.Value, fb.Weight, fb.Source, string(fb.Metadata),
	).Scan(&entry.ID, &entry.RequestID, &entry.TraceID, &entry.Value, &entry.Weight, &entry.Source, &rawMeta, &entry.CreatedBy, &entry.CreatedAt)
	if err != nil {
		return FeedbackEntry{}, feedbackWriteError("update", err)
	}
	if len(rawMeta) == 0 {
		entry.Metadata = json.RawMessage(`{}`)
	} else {
		entry.Metadata = json.RawMessage(rawMeta)
	}
	entry.CreatedAt = entry.CreatedAt.UTC()
	return entry, nil
}

// DeleteFeedback removes a feedback entry by ID from olp.request_feedback.
func DeleteFeedback(ctx context.Context, q database.Queryer, feedbackID string) error {
	var deletedID string
	err := q.QueryRow(ctx,
		`DELETE FROM olp.request_feedback WHERE id = $1 RETURNING id::text`,
		feedbackID,
	).Scan(&deletedID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgx.ErrNoRows
		}
		return fmt.Errorf("delete request feedback: %w", err)
	}
	return nil
}
