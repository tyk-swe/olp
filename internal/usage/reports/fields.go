package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

// ExportDeniedFieldsSettingKey is the olp.settings key holding the JSON array
// of installation-wide denied request export field names.
const ExportDeniedFieldsSettingKey = "export.denied_fields"

// ExportFormat identifies the serialization format of a request export.
type ExportFormat string

const (
	ExportFormatCSV   ExportFormat = "csv"
	ExportFormatJSONL ExportFormat = "jsonl"
)

// ParseExportFormat validates an async export format value.
func ParseExportFormat(raw string) (ExportFormat, error) {
	switch ExportFormat(strings.ToLower(strings.TrimSpace(raw))) {
	case ExportFormatCSV:
		return ExportFormatCSV, nil
	case ExportFormatJSONL:
		return ExportFormatJSONL, nil
	default:
		return "", problem.Fail(http.StatusBadRequest, "invalid_format", "Use a format of csv or jsonl.")
	}
}

// DefaultCSVFields is the canonical ordered list of CSV request export columns.
var DefaultCSVFields = []string{
	"request_id", "runtime_generation_id", "api_key_id", "origin", "parent_request_id", "route", "operation", "surface",
	"started_at", "completed_at", "status_code", "error_class", "total_latency_ms", "first_byte_ms", "attempt_count",
	"input_tokens", "output_tokens", "cached_input_tokens", "cache_write_input_tokens", "cache_write_5m_input_tokens", "cache_write_1h_input_tokens",
	"audio_input_tokens", "cached_audio_input_tokens", "audio_output_tokens", "image_input_tokens", "cached_image_input_tokens", "image_output_tokens",
	"training_tokens", "storage_byte_seconds", "cache_token_seconds", "container_sessions",
	"estimated_cost", "charge", "currency", "unpriced", "usage_complete", "end_user_digest", "session_id", "payload_captured", "payload_opted_out",
}

// DefaultEvalRecordFields is the canonical ordered list of eval_record JSONL fields.
var DefaultEvalRecordFields = []string{
	"request_id", "trace_id", "route", "model", "operation", "surface",
	"started_at", "completed_at", "status_code", "error_class", "total_latency_ms", "first_byte_ms", "attempt_count",
	"input_tokens", "output_tokens", "cached_input_tokens", "estimated_cost", "charge", "currency", "session_id",
	"feedback", "payload_available", "input", "output", "tool_calls",
}

// DefaultOpenAIMessagesFields is the canonical ordered list of openai_messages JSONL fields.
var DefaultOpenAIMessagesFields = []string{
	"request_id", "trace_id", "route", "model", "started_at", "status_code",
	"input_tokens", "output_tokens", "feedback_count", "feedback_score",
	"payload_available", "messages",
}

// PayloadExportFields are fields that contain locally retained request/response
// payloads and require authz.ReadPayloads.
var PayloadExportFields = []string{
	"input", "output", "tool_calls", "messages",
}

var (
	allKnownExportFields   []string
	knownExportFieldLookup map[string]struct{}
	payloadFieldLookup     map[string]struct{}
)

func init() {
	seen := make(map[string]struct{}, 64)
	for _, list := range [][]string{DefaultCSVFields, DefaultEvalRecordFields, DefaultOpenAIMessagesFields} {
		for _, field := range list {
			if _, ok := seen[field]; !ok {
				seen[field] = struct{}{}
				allKnownExportFields = append(allKnownExportFields, field)
			}
		}
	}
	slices.Sort(allKnownExportFields)
	knownExportFieldLookup = seen

	payloadFieldLookup = make(map[string]struct{}, len(PayloadExportFields))
	for _, field := range PayloadExportFields {
		payloadFieldLookup[field] = struct{}{}
	}
}

// AllExportFields returns a sorted copy of every recognized request export field
// across CSV and JSONL formats.
func AllExportFields() []string {
	out := make([]string, len(allKnownExportFields))
	copy(out, allKnownExportFields)
	return out
}

// FormatFields returns a copy of the canonical field list for the given export
// format and JSONL sub-format.
func FormatFields(format ExportFormat, jsonlFormat JSONLFormat) []string {
	var src []string
	switch format {
	case ExportFormatCSV:
		src = DefaultCSVFields
	case ExportFormatJSONL:
		if jsonlFormat == JSONLFormatOpenAIMessages {
			src = DefaultOpenAIMessagesFields
		} else {
			src = DefaultEvalRecordFields
		}
	default:
		return nil
	}
	out := make([]string, len(src))
	copy(out, src)
	return out
}

// IsKnownExportField reports whether field is a recognized export field in any format.
func IsKnownExportField(field string) bool {
	_, ok := knownExportFieldLookup[field]
	return ok
}

// IsPayloadExportField reports whether field carries captured request/response
// payload content and requires authz.ReadPayloads.
func IsPayloadExportField(field string) bool {
	_, ok := payloadFieldLookup[field]
	return ok
}

// FieldsRequirePayloadJoin reports whether any field in fields requires joining
// olp.request_captured_payloads.
func FieldsRequirePayloadJoin(fields []string) bool {
	for _, field := range fields {
		if field == "payload_available" || IsPayloadExportField(field) {
			return true
		}
	}
	return false
}

// ValidateDeniedFields normalizes, deduplicates, sorts, and validates a list of
// installation-wide denied export field names.
func ValidateDeniedFields(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(raw))
	unknown := make([]string, 0)
	normalized := make([]string, 0, len(raw))
	for _, item := range raw {
		field := strings.TrimSpace(item)
		if field == "" {
			continue
		}
		if !IsKnownExportField(field) {
			unknown = append(unknown, field)
			continue
		}
		if _, dup := seen[field]; !dup {
			seen[field] = struct{}{}
			normalized = append(normalized, field)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, problem.Invalid("denied_fields", fmt.Sprintf("Unknown export fields: %s.", strings.Join(unknown, ", ")))
	}
	slices.Sort(normalized)
	return normalized, nil
}

// ParseDeniedFieldsSetting decodes the JSON array stored under export.denied_fields.
func ParseDeniedFieldsSetting(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}, nil
	}
	var fields []string
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil {
		return nil, fmt.Errorf("parse %s setting: %w", ExportDeniedFieldsSettingKey, err)
	}
	if fields == nil {
		return []string{}, nil
	}
	return fields, nil
}

// LoadDeniedFields reads the installation-wide export.denied_fields list from
// olp.settings. When the setting row does not exist yet, it returns an empty slice.
func LoadDeniedFields(ctx context.Context, q database.Queryer) ([]string, error) {
	var raw string
	err := q.QueryRow(ctx, "SELECT value FROM olp.settings WHERE key = $1", ExportDeniedFieldsSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load denied export fields: %w", err)
	}
	return ParseDeniedFieldsSetting(raw)
}

// ParseFieldsQuery parses optional comma-separated and/or repeated `fields` query
// parameter values into a trimmed slice preserving order.
func ParseFieldsQuery(values []string) []string {
	var fields []string
	for _, raw := range values {
		for part := range strings.SplitSeq(raw, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				fields = append(fields, trimmed)
			}
		}
	}
	return fields
}

// ResolveExportFields validates requested fields against the format's allowed
// schema, installation-wide denied fields, and caller ReadPayloads permission.
// When requested is empty, it defaults to all permitted fields for the format,
// omitting denied fields (and omitting payload fields when !canReadPayloads for
// explicit projection, while preserving backwards-compatible default JSONL shape
// when denied is empty).
func ResolveExportFields(
	format ExportFormat,
	jsonlFormat JSONLFormat,
	requested []string,
	denied []string,
	canReadPayloads bool,
) ([]string, error) {
	allowed := FormatFields(format, jsonlFormat)
	if len(allowed) == 0 {
		return nil, problem.Fail(http.StatusBadRequest, "invalid_format", "Use a format of csv or jsonl.")
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, field := range allowed {
		allowedSet[field] = struct{}{}
	}
	deniedSet := make(map[string]struct{}, len(denied))
	for _, field := range denied {
		deniedSet[field] = struct{}{}
	}

	if len(requested) == 0 {
		effective := make([]string, 0, len(allowed))
		for _, field := range allowed {
			if _, isDenied := deniedSet[field]; isDenied {
				continue
			}
			if !canReadPayloads && IsPayloadExportField(field) {
				// For openai_messages, keep "messages" key (emitted as []) when not denied
				// so callers without ReadPayloads retain backwards-compatible schema.
				if !(format == ExportFormatJSONL && jsonlFormat == JSONLFormatOpenAIMessages && field == "messages") {
					continue
				}
			}
			effective = append(effective, field)
		}
		if len(effective) == 0 {
			return nil, problem.Fail(http.StatusBadRequest, "no_permitted_fields", "All fields for this export format are restricted by installation export settings.")
		}
		return effective, nil
	}

	seen := make(map[string]struct{}, len(requested))
	var unknown []string
	var restricted []string
	var forbiddenPayload []string
	effective := make([]string, 0, len(requested))

	for _, raw := range requested {
		field := strings.TrimSpace(raw)
		if field == "" {
			continue
		}
		if _, dup := seen[field]; dup {
			continue
		}
		seen[field] = struct{}{}
		if _, ok := allowedSet[field]; !ok {
			unknown = append(unknown, field)
			continue
		}
		if _, isDenied := deniedSet[field]; isDenied {
			restricted = append(restricted, field)
			continue
		}
		if !canReadPayloads && IsPayloadExportField(field) {
			forbiddenPayload = append(forbiddenPayload, field)
			continue
		}
		effective = append(effective, field)
	}

	if len(unknown) > 0 {
		return nil, problem.Fail(
			http.StatusBadRequest,
			"invalid_fields",
			fmt.Sprintf("Unknown or unsupported export fields for this format: %s.", strings.Join(unknown, ", ")),
		)
	}
	if len(restricted) > 0 {
		return nil, problem.Fail(
			http.StatusBadRequest,
			"denied_fields",
			fmt.Sprintf("Exporting restricted fields is not allowed: %s.", strings.Join(restricted, ", ")),
		)
	}
	if len(forbiddenPayload) > 0 {
		return nil, problem.Fail(
			http.StatusForbidden,
			"forbidden",
			fmt.Sprintf("Payload read permission is required to export fields: %s.", strings.Join(forbiddenPayload, ", ")),
		)
	}
	if len(effective) == 0 {
		return nil, problem.Fail(http.StatusBadRequest, "invalid_fields", "Select at least one export field.")
	}
	return effective, nil
}
