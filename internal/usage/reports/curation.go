package reports

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/platform/database"
)

// CapturedRequestRow is a lean request record joined with its non-expired
// locally retained redacted payload for dataset curation.
type CapturedRequestRow struct {
	RequestID        string
	TraceID          *string
	Route            string
	PayloadAvailable bool
	Input            json.RawMessage
	Output           *string
	ToolCalls        json.RawMessage
}

// ReadCapturedRequests returns requests matching filters newest first alongside
// their non-expired locally retained redacted payloads, bounded by maxScan rows.
func ReadCapturedRequests(ctx context.Context, q database.Queryer, filters RequestFilters, maxScan int) ([]CapturedRequestRow, error) {
	if maxScan < 1 {
		maxScan = 1
	}
	if maxScan > 2000 {
		maxScan = 2000
	}
	var query filterQuery
	query.push(`SELECT r.id::text, encode(r.trace_id, 'hex'), r.route_slug, (cp.request_id IS NOT NULL), cp.input, cp.output, cp.tool_calls` +
		` FROM olp.requests r` + requestFeedbackAggregateJoin +
		` LEFT JOIN olp.request_captured_payloads cp ON cp.request_id = r.id AND cp.expires_at > now()` +
		` WHERE true`)
	filters.push(&query)
	query.push(" ORDER BY r.started_at DESC, r.id DESC LIMIT " + query.bind(int64(maxScan)))

	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return nil, fmt.Errorf("read captured requests: %w", err)
	}
	defer rows.Close()

	results := []CapturedRequestRow{}
	for rows.Next() {
		var item CapturedRequestRow
		var inputRaw []byte
		var toolCallsRaw []byte
		if err := rows.Scan(&item.RequestID, &item.TraceID, &item.Route, &item.PayloadAvailable, &inputRaw, &item.Output, &toolCallsRaw); err != nil {
			return nil, fmt.Errorf("scan captured request: %w", err)
		}
		if len(inputRaw) > 0 {
			item.Input = json.RawMessage(inputRaw)
		}
		if len(toolCallsRaw) > 0 {
			item.ToolCalls = json.RawMessage(toolCallsRaw)
		}
		results = append(results, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read captured requests: %w", err)
	}
	return results, nil
}

// RenderMessageContent flattens a message content value (string, content-part
// array, or arbitrary JSON) into a plain text string.
func RenderMessageContent(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, elem := range v {
			switch item := elem.(type) {
			case string:
				if item != "" {
					parts = append(parts, item)
				}
			case map[string]any:
				if text, ok := item["text"].(string); ok && text != "" {
					parts = append(parts, text)
				} else if encoded, err := json.Marshal(item); err == nil {
					parts = append(parts, string(encoded))
				}
			default:
				if encoded, err := json.Marshal(item); err == nil {
					parts = append(parts, string(encoded))
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

// ExtractInputText extracts a representative user input string from a captured
// request input JSON document (chat messages, responses input, prompt, or raw JSON).
func ExtractInputText(inputRaw json.RawMessage) string {
	trimmed := bytes.TrimSpace(inputRaw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var direct string
	if json.Unmarshal(trimmed, &direct) == nil {
		return direct
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(trimmed, &doc) == nil {
		if rawMsgs, ok := doc["messages"]; ok && len(rawMsgs) > 0 {
			if text := extractTextFromMessageList(rawMsgs); text != "" {
				return text
			}
		}
		if rawInput, ok := doc["input"]; ok && len(rawInput) > 0 {
			var text string
			if json.Unmarshal(rawInput, &text) == nil {
				return text
			}
			if text := extractTextFromMessageList(rawInput); text != "" {
				return text
			}
		}
		if rawPrompt, ok := doc["prompt"]; ok && len(rawPrompt) > 0 {
			var text string
			if json.Unmarshal(rawPrompt, &text) == nil {
				return text
			}
		}
	}
	var compacted bytes.Buffer
	if json.Compact(&compacted, trimmed) == nil {
		return compacted.String()
	}
	return string(trimmed)
}

func extractTextFromMessageList(raw json.RawMessage) string {
	var msgs []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	if json.Unmarshal(raw, &msgs) != nil || len(msgs) == 0 {
		return ""
	}
	for _, msg := range slices.Backward(msgs) {
		if strings.EqualFold(msg.Role, "user") {
			if text := RenderMessageContent(msg.Content); text != "" {
				return text
			}
		}
	}
	for _, msg := range slices.Backward(msgs) {
		if !strings.EqualFold(msg.Role, "assistant") {
			if text := RenderMessageContent(msg.Content); text != "" {
				return text
			}
		}
	}
	return ""
}
