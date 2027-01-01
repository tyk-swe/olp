package reports

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/exportfmt"
)

func csvOptional[T string | bool | int32 | int64](value *T) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(*value)
}

func RequestCSV(items []RequestExportRow) ([]byte, error) {
	return RequestCSVWithFields(items, nil)
}

// RequestCSVWithFields encodes up to 10,000 request rows into a bounded 32 MiB
// CSV buffer containing only the specified columns (or DefaultCSVFields when
// fields is empty). Every projected cell is sanitized against spreadsheet
// formula injection via exportfmt.SanitizeCSVCell.
func RequestCSVWithFields(items []RequestExportRow, fields []string) ([]byte, error) {
	if len(items) > 10000 {
		return nil, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the request filters to at most 10000 requests.")
	}
	if len(fields) == 0 {
		fields = DefaultCSVFields
	}
	buffer := exportfmt.BoundedBuffer{Kind: "CSV"}
	writer := csv.NewWriter(&buffer)
	writer.UseCRLF = true
	if err := WriteRequestCSVHeader(writer, fields); err != nil {
		return nil, err
	}
	for _, item := range items {
		if err := WriteRequestCSVRow(writer, item, fields); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	return buffer.Bytes(), writer.Error()
}

// WriteRequestCSVHeader writes the projected CSV header row.
func WriteRequestCSVHeader(writer *csv.Writer, fields []string) error {
	if len(fields) == 0 {
		fields = DefaultCSVFields
	}
	header := make([]string, len(fields))
	for i, field := range fields {
		header[i] = exportfmt.SanitizeCSVCell(field)
	}
	return writer.Write(header)
}

// WriteRequestCSVRow writes a single projected RequestExportRow to writer with
// exportfmt.SanitizeCSVCell applied to every column.
func WriteRequestCSVRow(writer *csv.Writer, item RequestExportRow, fields []string) error {
	if len(fields) == 0 {
		fields = DefaultCSVFields
	}
	row := make([]string, len(fields))
	for i, field := range fields {
		row[i] = exportfmt.SanitizeCSVCell(requestCSVFieldValue(item, field))
	}
	return writer.Write(row)
}

func requestCSVFieldValue(item RequestExportRow, field string) string {
	switch field {
	case "request_id":
		return item.ID
	case "runtime_generation_id":
		return item.RuntimeGenerationID
	case "api_key_id":
		return csvOptional(item.APIKeyID)
	case "origin":
		return item.Origin
	case "parent_request_id":
		return csvOptional(item.ParentRequestID)
	case "route":
		return item.Route
	case "operation":
		return item.Operation
	case "surface":
		return item.Surface
	case "started_at":
		return item.StartedAt.UTC().Format(time.RFC3339Nano)
	case "completed_at":
		if item.CompletedAt == nil {
			return ""
		}
		return item.CompletedAt.UTC().Format(time.RFC3339Nano)
	case "status_code":
		return csvOptional(item.StatusCode)
	case "error_class":
		return csvOptional(item.ErrorClass)
	case "total_latency_ms":
		return csvOptional(item.TotalLatencyMS)
	case "first_byte_ms":
		return csvOptional(item.FirstByteMS)
	case "attempt_count":
		return strconv.FormatInt(int64(item.AttemptCount), 10)
	case "input_tokens":
		return csvOptional(item.InputTokens)
	case "output_tokens":
		return csvOptional(item.OutputTokens)
	case "cached_input_tokens":
		return csvOptional(item.CachedInputTokens)
	case "cache_write_input_tokens":
		return csvOptional(item.CacheWriteInputTokens)
	case "cache_write_5m_input_tokens":
		return csvOptional(item.CacheWrite5MInputTokens)
	case "cache_write_1h_input_tokens":
		return csvOptional(item.CacheWrite1HInputTokens)
	case "audio_input_tokens":
		return csvOptional(item.AudioInputTokens)
	case "cached_audio_input_tokens":
		return csvOptional(item.CachedAudioInputTokens)
	case "audio_output_tokens":
		return csvOptional(item.AudioOutputTokens)
	case "image_input_tokens":
		return csvOptional(item.ImageInputTokens)
	case "cached_image_input_tokens":
		return csvOptional(item.CachedImageInputTokens)
	case "image_output_tokens":
		return csvOptional(item.ImageOutputTokens)
	case "training_tokens":
		return csvOptional(item.TrainingTokens)
	case "storage_byte_seconds":
		return csvOptional(item.StorageByteSeconds)
	case "cache_token_seconds":
		return csvOptional(item.CacheTokenSeconds)
	case "container_sessions":
		return containerSessionsCSV(item.ContainerSessions)
	case "estimated_cost":
		return csvOptional(item.EstimatedCost)
	case "charge":
		return csvOptional(item.Charge)
	case "currency":
		return csvOptional(item.Currency)
	case "unpriced":
		return csvOptional(item.Unpriced)
	case "usage_complete":
		return csvOptional(item.UsageComplete)
	case "end_user_digest":
		return item.EndUserDigest
	case "session_id":
		return csvOptional(item.SessionID)
	case "payload_captured":
		return strconv.FormatBool(item.PayloadCaptured)
	case "payload_opted_out":
		return strconv.FormatBool(item.PayloadOptedOut)
	default:
		return ""
	}
}

func UsageCSV(filters Filters, dimension Dimension, summary Summary, breakdown Breakdown) ([]byte, error) {
	if len(breakdown.Items) > 10000 {
		return nil, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the usage filters to at most 10000 groups.")
	}
	buffer := exportfmt.BoundedBuffer{Kind: "CSV"}
	writer := csv.NewWriter(&buffer)
	writer.UseCRLF = true
	if err := writer.Write([]string{
		"row_type", "dimension", "dimension_value", "start", "end", "request_count", "input_tokens", "output_tokens", "cached_input_tokens",
		"cache_write_input_tokens", "cache_write_5m_input_tokens", "cache_write_1h_input_tokens",
		"audio_input_tokens", "cached_audio_input_tokens", "audio_output_tokens", "image_input_tokens", "cached_image_input_tokens", "image_output_tokens",
		"training_tokens", "storage_byte_seconds", "cache_token_seconds", "container_sessions",
		"media_units", "estimated_cost", "currency",
		"unpriced_count", "incomplete_count", "range_complete", "approximate", "excluded_partial_aggregate_boundaries", "complete",
		"request_metadata_gap_events", "uncertain_request_metadata_gap_count", "estimated_input_tokens", "reported_input_tokens", "estimated_attempt_count",
		"allocated_commitment", "charge", "uncharged_attempt_count",
	}); err != nil {
		return nil, err
	}
	write := func(kind, value string, totals Totals, coverage Coverage) error {
		if !totals.valid() {
			return errInvalidUsageCount
		}
		row := []string{
			kind, string(dimension), value, filters.Start.UTC().Format(time.RFC3339Nano), filters.End.UTC().Format(time.RFC3339Nano),
			strconv.FormatInt(totals.RequestCount, 10), totals.InputTokens, totals.OutputTokens, totals.CachedInputTokens, totals.CacheWriteInputTokens,
			totals.CacheWrite5MInputTokens, totals.CacheWrite1HInputTokens,
			totals.AudioInputTokens, totals.CachedAudioInputTokens, totals.AudioOutputTokens,
			totals.ImageInputTokens, totals.CachedImageInputTokens, totals.ImageOutputTokens,
			totals.TrainingTokens, totals.StorageByteSeconds, totals.CacheTokenSeconds, stringJSON(totals.ContainerSessions),
			totals.MediaUnits, csvOptional(totals.EstimatedCost), csvOptional(totals.Currency),
			strconv.FormatInt(totals.UnpricedCount, 10), strconv.FormatInt(totals.IncompleteCount, 10), strconv.FormatBool(coverage.RangeComplete),
			strconv.FormatBool(coverage.Approximate), strconv.Itoa(coverage.ExcludedBoundaries), strconv.FormatBool(summary.Complete),
			strconv.FormatInt(summary.GapEvents, 10), strconv.FormatInt(summary.UncertainGapCount, 10), totals.EstimatedInputTokens, totals.ReportedInputTokens,
			strconv.FormatInt(totals.EstimatedAttemptCount, 10), totals.AllocatedCommitment,
			csvOptional(totals.Charge), strconv.FormatInt(totals.UnchargedAttemptCount, 10),
		}
		for i, value := range row {
			row[i] = exportfmt.SanitizeCSVCell(value)
		}
		return writer.Write(row)
	}
	if err := write("summary", "", summary.Totals, summary.Coverage); err != nil {
		return nil, err
	}
	for _, item := range breakdown.Items {
		if err := write("breakdown", item.Dimension, item.Totals, breakdown.Coverage); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func containerSessionsCSV(sessions map[string]int64) string {
	if sessions == nil {
		return ""
	}
	return stringJSON(sessions)
}

func stringJSON(value any) string {
	data, _ := json.Marshal(value)
	if string(data) == "null" {
		return "{}"
	}
	return string(data)
}
