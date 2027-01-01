package reports

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/exportfmt"
	"github.com/tyk-swe/olp/internal/usage"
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

// ReadRequestJSONLExport encodes each request as it is read so the byte limit
// applies before retaining thousands of potentially large payloads in memory.
// When includePayloads is false, locally retained payloads are not joined or
// emitted and every row reports payload_available as false.
func ReadRequestJSONLExport(ctx context.Context, q database.Queryer, filters RequestFilters, format JSONLFormat, includePayloads bool) (JSONLExportResult, error) {
	return ReadRequestJSONLExportWithFields(ctx, q, filters, format, includePayloads, nil)
}

// ReadRequestJSONLExportWithFields encodes up to 10,000 request rows into a
// bounded 32 MiB JSONL buffer containing only the specified fields (or all
// format fields when fields is empty).
func ReadRequestJSONLExportWithFields(ctx context.Context, q database.Queryer, filters RequestFilters, format JSONLFormat, includePayloads bool, fields []string) (JSONLExportResult, error) {
	includeFeedbackEntries := format != JSONLFormatOpenAIMessages && (len(fields) == 0 || slices.Contains(fields, "feedback"))
	joinPayloads := includePayloads && (len(fields) == 0 || FieldsRequirePayloadJoin(fields))
	query := buildRequestPageQuery(filters, requestPageQueryOptions{
		limit:                  10001,
		includeAttemptModel:    len(fields) == 0 || slices.Contains(fields, "model"),
		includeFeedbackEntries: includeFeedbackEntries,
		includeCapturedPayload: joinPayloads,
	})
	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return JSONLExportResult{}, err
	}
	defer rows.Close()
	buffer := newJSONLBuffer()
	var payloadReads []JSONLExportPayloadRef
	includeModel := len(fields) == 0 || slices.Contains(fields, "model")
	for rows.Next() {
		item, payloadRef, err := scanRequestJSONLRow(rows, includeModel, includeFeedbackEntries, joinPayloads)
		if err != nil {
			return JSONLExportResult{}, err
		}
		if payloadRef != nil {
			payloadReads = append(payloadReads, *payloadRef)
		}
		if err := buffer.appendRowWithFields(item, format, fields); err != nil {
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

// ReadRequestJSONLExportBatch reads one keyset-paginated batch of JSONL export
// rows ordered by (r.started_at DESC, r.id DESC) for streaming async exports.
func ReadRequestJSONLExportBatch(
	ctx context.Context,
	q database.Queryer,
	filters RequestFilters,
	format JSONLFormat,
	includePayloads bool,
	fields []string,
	cursor *usage.Cursor,
	batchSize int,
) ([]RequestJSONLRow, []JSONLExportPayloadRef, *usage.Cursor, error) {
	if batchSize < 1 {
		batchSize = 500
	}
	includeModel := len(fields) == 0 || slices.Contains(fields, "model")
	includeFeedbackEntries := format != JSONLFormatOpenAIMessages && (len(fields) == 0 || slices.Contains(fields, "feedback"))
	joinPayloads := includePayloads && (len(fields) == 0 || FieldsRequirePayloadJoin(fields))
	query := buildRequestPageQuery(filters, requestPageQueryOptions{
		cursor:                 cursor,
		limit:                  int64(batchSize) + 1,
		includeAttemptModel:    includeModel,
		includeFeedbackEntries: includeFeedbackEntries,
		includeCapturedPayload: joinPayloads,
	})
	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	items := make([]RequestJSONLRow, 0, batchSize)
	var payloadReads []JSONLExportPayloadRef
	for rows.Next() {
		item, payloadRef, err := scanRequestJSONLRow(rows, includeModel, includeFeedbackEntries, joinPayloads)
		if err != nil {
			return nil, nil, nil, err
		}
		items = append(items, item)
		if payloadRef != nil {
			payloadReads = append(payloadReads, *payloadRef)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	var next *usage.Cursor
	if len(items) > batchSize {
		items = items[:batchSize]
		if len(payloadReads) > 0 && payloadReads[len(payloadReads)-1].RequestID != items[len(items)-1].ID {
			// If the extra lookahead row had a payload read, drop it so audits match exported rows.
			if len(payloadReads) > 0 {
				trimmed := make([]JSONLExportPayloadRef, 0, len(payloadReads))
				included := make(map[string]struct{}, len(items))
				for _, it := range items {
					included[it.ID] = struct{}{}
				}
				for _, ref := range payloadReads {
					if _, ok := included[ref.RequestID]; ok {
						trimmed = append(trimmed, ref)
					}
				}
				payloadReads = trimmed
			}
		}
		last := items[len(items)-1]
		next = &usage.Cursor{At: last.StartedAt, ID: last.ID}
	}
	return items, payloadReads, next, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRequestJSONLRow(rows rowScanner, includeModel, includeFeedbackEntries, joinPayloads bool) (RequestJSONLRow, *JSONLExportPayloadRef, error) {
	var item RequestJSONLRow
	var feedbackRaw []byte
	var projectID *string
	var inputRaw []byte
	var toolCallsRaw []byte
	targets := item.RequestListItem.scanTargets()
	if includeModel {
		targets = append(targets, &item.Model)
	}
	if includeFeedbackEntries {
		targets = append(targets, &feedbackRaw)
	}
	if joinPayloads {
		targets = append(targets, &projectID, &item.PayloadAvailable, &inputRaw, &item.Output, &toolCallsRaw)
	}
	if err := rows.Scan(targets...); err != nil {
		return RequestJSONLRow{}, nil, err
	}
	item.normalize()
	if includeFeedbackEntries {
		if len(feedbackRaw) > 0 {
			if err := json.Unmarshal(feedbackRaw, &item.FeedbackEntries); err != nil {
				return RequestJSONLRow{}, nil, err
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
	}
	var payloadRef *JSONLExportPayloadRef
	if joinPayloads {
		if len(inputRaw) > 0 {
			item.Input = json.RawMessage(inputRaw)
		}
		if len(toolCallsRaw) > 0 {
			item.ToolCalls = json.RawMessage(toolCallsRaw)
		}
		if item.PayloadAvailable {
			payloadRef = &JSONLExportPayloadRef{
				RequestID: item.ID,
				ProjectID: projectID,
			}
		}
	}
	return item, payloadRef, nil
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
	return b.appendRowWithFields(item, format, nil)
}

func (b *jsonlBuffer) appendRowWithFields(item RequestJSONLRow, format JSONLFormat, fields []string) error {
	if b.count >= 10000 {
		return problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the request filters to at most 10000 requests.")
	}
	b.count++
	return WriteRequestJSONLRow(b, item, format, fields)
}

// WriteRequestJSONLRow encodes a single RequestJSONLRow as a newline-terminated
// JSON object. When fields is empty or matches the full default list for the
// format in order, it emits the canonical struct directly; otherwise it emits a
// projected JSON object containing only the requested fields in caller order.
func WriteRequestJSONLRow(w io.Writer, item RequestJSONLRow, format JSONLFormat, fields []string) error {
	if format == JSONLFormatOpenAIMessages {
		line := buildOpenAIMessagesLine(item)
		if len(fields) == 0 || slices.Equal(fields, DefaultOpenAIMessagesFields) {
			return json.NewEncoder(w).Encode(line)
		}
		return writeProjectedOpenAIMessagesLine(w, line, fields)
	}
	line := buildEvalRecordLine(item)
	if len(fields) == 0 || slices.Equal(fields, DefaultEvalRecordFields) {
		return json.NewEncoder(w).Encode(line)
	}
	return writeProjectedEvalRecordLine(w, line, fields)
}

func writeProjectedEvalRecordLine(w io.Writer, line evalRecordLine, fields []string) error {
	var buf bytes.Buffer
	buf.WriteByte('{')
	written := 0
	writeField := func(name string, val any, omitEmpty bool) error {
		if omitEmpty {
			switch v := val.(type) {
			case *string:
				if v == nil {
					return nil
				}
			case string:
				if v == "" {
					return nil
				}
			case json.RawMessage:
				if len(v) == 0 {
					return nil
				}
			}
		}
		encoded, err := json.Marshal(val)
		if err != nil {
			return err
		}
		if written > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		buf.WriteString(name)
		buf.WriteString(`":`)
		buf.Write(encoded)
		written++
		return nil
	}
	for _, field := range fields {
		var err error
		switch field {
		case "request_id":
			err = writeField(field, line.RequestID, false)
		case "trace_id":
			err = writeField(field, line.TraceID, true)
		case "route":
			err = writeField(field, line.Route, false)
		case "model":
			err = writeField(field, line.Model, true)
		case "operation":
			err = writeField(field, line.Operation, false)
		case "surface":
			err = writeField(field, line.Surface, false)
		case "started_at":
			err = writeField(field, line.StartedAt, false)
		case "completed_at":
			err = writeField(field, line.CompletedAt, true)
		case "status_code":
			err = writeField(field, line.StatusCode, false)
		case "error_class":
			err = writeField(field, line.ErrorClass, true)
		case "total_latency_ms":
			err = writeField(field, line.TotalLatencyMS, false)
		case "first_byte_ms":
			err = writeField(field, line.FirstByteMS, false)
		case "attempt_count":
			err = writeField(field, line.AttemptCount, false)
		case "input_tokens":
			err = writeField(field, line.InputTokens, false)
		case "output_tokens":
			err = writeField(field, line.OutputTokens, false)
		case "cached_input_tokens":
			err = writeField(field, line.CachedInputTokens, false)
		case "estimated_cost":
			err = writeField(field, line.EstimatedCost, false)
		case "charge":
			err = writeField(field, line.Charge, false)
		case "currency":
			err = writeField(field, line.Currency, false)
		case "session_id":
			err = writeField(field, line.SessionID, true)
		case "feedback":
			err = writeField(field, line.Feedback, false)
		case "payload_available":
			err = writeField(field, line.PayloadAvailable, false)
		case "input":
			err = writeField(field, line.Input, true)
		case "output":
			err = writeField(field, line.Output, true)
		case "tool_calls":
			err = writeField(field, line.ToolCalls, true)
		}
		if err != nil {
			return err
		}
	}
	buf.WriteString("}\n")
	_, err := w.Write(buf.Bytes())
	return err
}

func writeProjectedOpenAIMessagesLine(w io.Writer, line openAIMessagesLine, fields []string) error {
	var buf bytes.Buffer
	buf.WriteByte('{')
	written := 0
	writeField := func(name string, val any, omitEmpty bool) error {
		if omitEmpty {
			if s, ok := val.(*string); ok && s == nil {
				return nil
			}
		}
		encoded, err := json.Marshal(val)
		if err != nil {
			return err
		}
		if written > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		buf.WriteString(name)
		buf.WriteString(`":`)
		buf.Write(encoded)
		written++
		return nil
	}
	for _, field := range fields {
		var err error
		switch field {
		case "request_id":
			err = writeField(field, line.RequestID, false)
		case "trace_id":
			err = writeField(field, line.TraceID, true)
		case "route":
			err = writeField(field, line.Route, false)
		case "model":
			err = writeField(field, line.Model, true)
		case "started_at":
			err = writeField(field, line.StartedAt, false)
		case "status_code":
			err = writeField(field, line.StatusCode, false)
		case "input_tokens":
			err = writeField(field, line.InputTokens, false)
		case "output_tokens":
			err = writeField(field, line.OutputTokens, false)
		case "feedback_count":
			err = writeField(field, line.FeedbackCount, false)
		case "feedback_score":
			err = writeField(field, line.FeedbackScore, false)
		case "payload_available":
			err = writeField(field, line.PayloadAvailable, false)
		case "messages":
			err = writeField(field, line.Messages, false)
		}
		if err != nil {
			return err
		}
	}
	buf.WriteString("}\n")
	_, err := w.Write(buf.Bytes())
	return err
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
