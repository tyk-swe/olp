package reports

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/exportfmt"
)

// JSONLFormat selects the per-line JSON object structure emitted by the JSONL export.
type JSONLFormat string

const (
	JSONLFormatEvalRecord     JSONLFormat = "eval_record"
	JSONLFormatOpenAIMessages JSONLFormat = "openai_messages"
)

// ParseJSONLFormat validates the requested JSONL export format, defaulting to eval_record.
func ParseJSONLFormat(raw string) (JSONLFormat, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(JSONLFormatEvalRecord):
		return JSONLFormatEvalRecord, nil
	case string(JSONLFormatOpenAIMessages):
		return JSONLFormatOpenAIMessages, nil
	default:
		return "", problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a format of eval_record or openai_messages.")
	}
}

// RequestJSONLRow is one request row enriched with its model, feedback entries,
// and optional non-expired locally retained redacted payload.
type RequestJSONLRow struct {
	RequestExportRow
	Model            *string
	FeedbackEntries  []FeedbackEntry
	PayloadAvailable bool
	Input            json.RawMessage
	Output           *string
	ToolCalls        json.RawMessage
}

type jsonlBuffer struct {
	exportfmt.BoundedBuffer
	count int
}

func newJSONLBuffer() jsonlBuffer {
	return jsonlBuffer{BoundedBuffer: exportfmt.BoundedBuffer{Kind: "JSONL"}}
}

// JSONLExportPayloadRef identifies a request whose locally retained payload was
// included in a JSONL export so the caller can record request.payload.read audits.
type JSONLExportPayloadRef struct {
	RequestID string
	ProjectID *string
}

// JSONLExportResult holds the encoded JSONL payload bytes alongside the
// requests whose locally retained payloads were exported.
type JSONLExportResult struct {
	Data         []byte
	PayloadReads []JSONLExportPayloadRef
}

const requestJSONLExportBaseSelect = `SELECT ` + requestListSelectColumns + `,
 u.container_sessions,
 (SELECT a.upstream_model FROM olp.attempts a WHERE a.request_id = r.id AND a.request_started_at = r.started_at ORDER BY a.committed DESC, a.ordinal DESC LIMIT 1),
 COALESCE((SELECT jsonb_agg(jsonb_build_object(
    'id', fb_e.id::text,
    'request_id', fb_e.request_id::text,
    'trace_id', encode(fb_e.trace_id, 'hex'),
    'value', fb_e.value,
    'weight', fb_e.weight,
    'source', fb_e.source,
    'metadata', fb_e.metadata,
    'created_by', fb_e.created_by::text,
    'created_at', fb_e.created_at
  ) ORDER BY fb_e.created_at DESC, fb_e.id DESC)
  FROM olp.request_feedback fb_e
  WHERE fb_e.request_id = r.id AND fb_e.request_started_at = r.started_at), '[]'::jsonb)`

const requestJSONLExportMetadataColumns = requestJSONLExportBaseSelect + requestContainerUsageJoin

const requestJSONLExportPayloadColumns = requestJSONLExportBaseSelect + `,
 (SELECT k.project_id::text FROM olp.api_keys k WHERE k.id = r.api_key_id),
 (cp.request_id IS NOT NULL), cp.input, cp.output, cp.tool_calls` + requestContainerUsageJoin + `
 LEFT JOIN olp.request_captured_payloads cp ON cp.request_id = r.id AND cp.expires_at > now()`

// ReadRequestJSONLExport encodes each request as it is read so the byte limit
// applies before retaining thousands of potentially large payloads in memory.
// When includePayloads is false, locally retained payloads are not joined or
// emitted and every row reports payload_available as false.
func ReadRequestJSONLExport(ctx context.Context, q database.Queryer, filters RequestFilters, format JSONLFormat, includePayloads bool) (JSONLExportResult, error) {
	var query filterQuery
	if includePayloads {
		query.push(requestJSONLExportPayloadColumns + " WHERE true")
	} else {
		query.push(requestJSONLExportMetadataColumns + " WHERE true")
	}
	filters.push(&query)
	query.push(" ORDER BY r.started_at DESC, r.id DESC LIMIT 10001")
	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return JSONLExportResult{}, err
	}
	defer rows.Close()
	buffer := newJSONLBuffer()
	var payloadReads []JSONLExportPayloadRef
	for rows.Next() {
		var item RequestJSONLRow
		var feedbackRaw []byte
		var projectID *string
		var inputRaw []byte
		var toolCallsRaw []byte
		targets := append(item.RequestExportRow.scanTargets(), &item.Model, &feedbackRaw)
		if includePayloads {
			targets = append(targets, &projectID, &item.PayloadAvailable, &inputRaw, &item.Output, &toolCallsRaw)
		}
		if err := rows.Scan(targets...); err != nil {
			return JSONLExportResult{}, err
		}
		item.normalize()
		if len(feedbackRaw) > 0 {
			if err := json.Unmarshal(feedbackRaw, &item.FeedbackEntries); err != nil {
				return JSONLExportResult{}, err
			}
			for i := range item.FeedbackEntries {
				item.FeedbackEntries[i].CreatedAt = item.FeedbackEntries[i].CreatedAt.UTC()
				if len(item.FeedbackEntries[i].Metadata) == 0 {
					item.FeedbackEntries[i].Metadata = json.RawMessage(`{}`)
				}
			}
		} else {
			item.FeedbackEntries = []FeedbackEntry{}
		}
		if includePayloads {
			if len(inputRaw) > 0 {
				item.Input = json.RawMessage(inputRaw)
			}
			if len(toolCallsRaw) > 0 {
				item.ToolCalls = json.RawMessage(toolCallsRaw)
			}
			if item.PayloadAvailable {
				payloadReads = append(payloadReads, JSONLExportPayloadRef{
					RequestID: item.ID,
					ProjectID: projectID,
				})
			}
		}
		if err := buffer.appendRow(item, format); err != nil {
			return JSONLExportResult{}, err
		}
	}
	if err := rows.Err(); err != nil {
		return JSONLExportResult{}, err
	}
	return JSONLExportResult{
		Data:         buffer.Bytes(),
		PayloadReads: payloadReads,
	}, nil
}

type evalFeedbackSummary struct {
	Count           int64           `json:"count"`
	WeightedAverage *float64        `json:"weighted_average"`
	Entries         []FeedbackEntry `json:"entries"`
}

type evalRecordLine struct {
	RequestID         string              `json:"request_id"`
	TraceID           *string             `json:"trace_id,omitempty"`
	Route             string              `json:"route"`
	Model             *string             `json:"model,omitempty"`
	Operation         string              `json:"operation"`
	Surface           string              `json:"surface"`
	StartedAt         string              `json:"started_at"`
	CompletedAt       *string             `json:"completed_at,omitempty"`
	StatusCode        *int32              `json:"status_code"`
	ErrorClass        *string             `json:"error_class,omitempty"`
	TotalLatencyMS    *int64              `json:"total_latency_ms"`
	FirstByteMS       *int64              `json:"first_byte_ms"`
	AttemptCount      int32               `json:"attempt_count"`
	InputTokens       *int64              `json:"input_tokens"`
	OutputTokens      *int64              `json:"output_tokens"`
	CachedInputTokens *int64              `json:"cached_input_tokens"`
	EstimatedCost     *string             `json:"estimated_cost"`
	Charge            *string             `json:"charge"`
	Currency          *string             `json:"currency"`
	SessionID         string              `json:"session_id,omitempty"`
	Feedback          evalFeedbackSummary `json:"feedback"`
	PayloadAvailable  bool                `json:"payload_available"`
	Input             json.RawMessage     `json:"input,omitempty"`
	Output            *string             `json:"output,omitempty"`
	ToolCalls         json.RawMessage     `json:"tool_calls,omitempty"`
}

type openAIMessage struct {
	Role      string            `json:"role"`
	Content   any               `json:"content,omitempty"`
	ToolCalls []json.RawMessage `json:"tool_calls,omitempty"`
}

type openAIMessagesLine struct {
	RequestID        string          `json:"request_id"`
	TraceID          *string         `json:"trace_id,omitempty"`
	Route            string          `json:"route"`
	Model            *string         `json:"model,omitempty"`
	StartedAt        string          `json:"started_at"`
	StatusCode       *int32          `json:"status_code"`
	InputTokens      *int64          `json:"input_tokens"`
	OutputTokens     *int64          `json:"output_tokens"`
	FeedbackCount    int64           `json:"feedback_count"`
	FeedbackScore    *float64        `json:"feedback_score"`
	PayloadAvailable bool            `json:"payload_available"`
	Messages         []openAIMessage `json:"messages"`
}

func (b *jsonlBuffer) appendRow(item RequestJSONLRow, format JSONLFormat) error {
	if b.count >= 10000 {
		return problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the request filters to at most 10000 requests.")
	}
	b.count++
	enc := json.NewEncoder(b)
	if format == JSONLFormatOpenAIMessages {
		return enc.Encode(buildOpenAIMessagesLine(item))
	}
	return enc.Encode(buildEvalRecordLine(item))
}

func buildEvalRecordLine(item RequestJSONLRow) evalRecordLine {
	var completedAt *string
	if item.CompletedAt != nil {
		formatted := item.CompletedAt.UTC().Format(time.RFC3339Nano)
		completedAt = &formatted
	}
	entries := item.FeedbackEntries
	if entries == nil {
		entries = []FeedbackEntry{}
	}
	line := evalRecordLine{
		RequestID:         item.ID,
		TraceID:           item.TraceID,
		Route:             item.Route,
		Model:             item.Model,
		Operation:         item.Operation,
		Surface:           item.Surface,
		StartedAt:         item.StartedAt.UTC().Format(time.RFC3339Nano),
		CompletedAt:       completedAt,
		StatusCode:        item.StatusCode,
		ErrorClass:        item.ErrorClass,
		TotalLatencyMS:    item.TotalLatencyMS,
		FirstByteMS:       item.FirstByteMS,
		AttemptCount:      item.AttemptCount,
		InputTokens:       item.InputTokens,
		OutputTokens:      item.OutputTokens,
		CachedInputTokens: item.CachedInputTokens,
		EstimatedCost:     item.EstimatedCost,
		Charge:            item.Charge,
		Currency:          item.Currency,
		SessionID:         csvOptional(item.SessionID),
		Feedback: evalFeedbackSummary{
			Count:           item.FeedbackCount,
			WeightedAverage: item.FeedbackScore,
			Entries:         entries,
		},
		PayloadAvailable: item.PayloadAvailable,
	}
	if item.PayloadAvailable {
		line.Input = item.Input
		line.Output = item.Output
		line.ToolCalls = item.ToolCalls
	}
	return line
}

func buildOpenAIMessagesLine(item RequestJSONLRow) openAIMessagesLine {
	messages := []openAIMessage{}
	if item.PayloadAvailable {
		messages = extractOpenAIMessages(item.Input, item.Output, item.ToolCalls)
	}
	return openAIMessagesLine{
		RequestID:        item.ID,
		TraceID:          item.TraceID,
		Route:            item.Route,
		Model:            item.Model,
		StartedAt:        item.StartedAt.UTC().Format(time.RFC3339Nano),
		StatusCode:       item.StatusCode,
		InputTokens:      item.InputTokens,
		OutputTokens:     item.OutputTokens,
		FeedbackCount:    item.FeedbackCount,
		FeedbackScore:    item.FeedbackScore,
		PayloadAvailable: item.PayloadAvailable,
		Messages:         messages,
	}
}

func extractOpenAIMessages(inputRaw json.RawMessage, output *string, toolCallsRaw json.RawMessage) []openAIMessage {
	messages := []openAIMessage{}
	if len(inputRaw) > 0 {
		var inputDoc map[string]json.RawMessage
		if json.Unmarshal(inputRaw, &inputDoc) == nil {
			for _, sysKey := range []string{"system", "instructions", "preamble"} {
				if raw, ok := inputDoc[sysKey]; ok && len(raw) > 0 {
					var text string
					if json.Unmarshal(raw, &text) == nil && text != "" {
						messages = append(messages, openAIMessage{Role: "system", Content: text})
					}
				}
			}
			if rawMsgs, ok := inputDoc["messages"]; ok && len(rawMsgs) > 0 {
				var parsed []openAIMessage
				if json.Unmarshal(rawMsgs, &parsed) == nil {
					messages = append(messages, parsed...)
				}
			} else if rawInput, ok := inputDoc["input"]; ok && len(rawInput) > 0 {
				var text string
				if json.Unmarshal(rawInput, &text) == nil && text != "" {
					messages = append(messages, openAIMessage{Role: "user", Content: text})
				} else {
					var parsed []openAIMessage
					if json.Unmarshal(rawInput, &parsed) == nil {
						messages = append(messages, parsed...)
					}
				}
			} else if rawPrompt, ok := inputDoc["prompt"]; ok && len(rawPrompt) > 0 {
				var text string
				if json.Unmarshal(rawPrompt, &text) == nil && text != "" {
					messages = append(messages, openAIMessage{Role: "user", Content: text})
				}
			}
		}
	}
	var toolCalls []json.RawMessage
	if len(toolCallsRaw) > 0 {
		_ = json.Unmarshal(toolCallsRaw, &toolCalls)
	}
	if (output != nil && *output != "") || len(toolCalls) > 0 {
		assistant := openAIMessage{Role: "assistant"}
		if output != nil && *output != "" {
			assistant.Content = *output
		}
		if len(toolCalls) > 0 {
			assistant.ToolCalls = toolCalls
		}
		messages = append(messages, assistant)
	}
	return messages
}
