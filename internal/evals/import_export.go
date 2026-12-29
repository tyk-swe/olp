package evals

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

const (
	ImportFormatJSONL = "jsonl"
	ImportFormatCSV   = "csv"
)

type BulkImportRequest struct {
	Format  string `json:"format,omitempty"`
	Content string `json:"content"`
}

type BulkImportResponse struct {
	CreatedCount int           `json:"created_count"`
	ItemCount    int           `json:"item_count"`
	Items        []DatasetItem `json:"items"`
}

type ImportLogFilters struct {
	Route            *string  `json:"route,omitempty"`
	ProviderID       *string  `json:"provider_id,omitempty"`
	Model            *string  `json:"model,omitempty"`
	APIKeyID         *string  `json:"api_key_id,omitempty"`
	ProjectID        *string  `json:"project_id,omitempty"`
	Operation        *string  `json:"operation,omitempty"`
	StatusCode       *int     `json:"status_code,omitempty"`
	StatusClass      *string  `json:"status_class,omitempty"`
	CacheResult      *string  `json:"cache_result,omitempty"`
	TraceID          *string  `json:"trace_id,omitempty"`
	RequestID        *string  `json:"request_id,omitempty"`
	ErrorClass       *string  `json:"error_class,omitempty"`
	AttributionKey   *string  `json:"attribution_key,omitempty"`
	AttributionValue *string  `json:"attribution_value,omitempty"`
	Attribution      []string `json:"attribution,omitempty"`
	AttributionMatch string   `json:"attribution_match,omitempty"`
	SessionID        *string  `json:"session_id,omitempty"`
	StartedAfter     *string  `json:"started_after,omitempty"`
	StartedBefore    *string  `json:"started_before,omitempty"`
	HasFeedback      *bool    `json:"has_feedback,omitempty"`
	FeedbackMin      *float64 `json:"feedback_min,omitempty"`
	FeedbackMax      *float64 `json:"feedback_max,omitempty"`
	Search           *string  `json:"search,omitempty"`
	HasPayload       *bool    `json:"has_payload,omitempty"`
}

type ImportFromLogsRequest struct {
	MaxItems int              `json:"max_items,omitempty"`
	Filters  ImportLogFilters `json:"filters,omitzero"`
}

type ImportFromLogsResponse struct {
	CreatedCount int `json:"created_count"`
	SkippedCount int `json:"skipped_count"`
	ItemCount    int `json:"item_count"`
}

type datasetExportLine struct {
	Input          string                     `json:"input"`
	Variables      map[string]json.RawMessage `json:"variables"`
	ExpectedOutput string                     `json:"expected_output"`
	Metadata       map[string]any             `json:"metadata"`
}

// EncodeDatasetItemsJSONL serializes dataset items as OLP native NDJSON lines
// suitable for lossless re-import.
func EncodeDatasetItemsJSONL(items []DatasetItem) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, item := range items {
		vars := item.Variables
		if vars == nil {
			vars = map[string]json.RawMessage{}
		}
		meta := item.Metadata
		if meta == nil {
			meta = map[string]any{}
		}
		if err := enc.Encode(datasetExportLine{
			Input:          item.Input,
			Variables:      vars,
			ExpectedOutput: item.ExpectedOutput,
			Metadata:       meta,
		}); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// ParseBulkItems parses JSONL (OLP native, eval_record, or openai_messages) or
// CSV payloads into validated DatasetItemWrite records, reporting 1-based line
// numbers on parse or validation errors.
func ParseBulkItems(format string, raw []byte) ([]DatasetItemWrite, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, problem.Invalid("import", "Import payload is empty.")
	}
	normalizedFormat := strings.ToLower(strings.TrimSpace(format))
	if normalizedFormat == "" {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			normalizedFormat = ImportFormatJSONL
		} else {
			normalizedFormat = ImportFormatCSV
		}
	}
	var (
		items []DatasetItemWrite
		err   error
	)
	switch normalizedFormat {
	case ImportFormatJSONL, "ndjson":
		items, err = parseJSONLItems(raw)
	case ImportFormatCSV:
		items, err = parseCSVItems(raw)
	default:
		return nil, problem.Invalid("format", "Use a format of jsonl or csv.")
	}
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, problem.Invalid("import", "Import payload contains no dataset items.")
	}
	if len(items) > HardMaxItems {
		return nil, problem.Invalid("import", fmt.Sprintf("Import contains %d items, exceeding the maximum of %d per dataset.", len(items), HardMaxItems))
	}
	return items, nil
}

func parseJSONLItems(raw []byte) ([]DatasetItemWrite, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var items []DatasetItemWrite
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		item, err := parseJSONLObject(line, lineNum)
		if err != nil {
			return nil, problem.Invalid("import", err.Error())
		}
		if err := item.Validate(); err != nil {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: %s", lineNum, err.Error()))
		}
		items = append(items, item)
		if len(items) > HardMaxItems {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: import exceeds maximum of %d items per dataset", lineNum, HardMaxItems))
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: line exceeds maximum supported length", lineNum+1))
		}
		return nil, problem.Invalid("import", fmt.Sprintf("line %d: %v", lineNum, err))
	}
	return items, nil
}

func parseJSONLObject(line []byte, lineNum int) (DatasetItemWrite, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return DatasetItemWrite{}, fmt.Errorf("line %d: invalid JSON object: %v", lineNum, err)
	}
	if fields == nil {
		return DatasetItemWrite{}, fmt.Errorf("line %d: expected a JSON object", lineNum)
	}

	// Format 1: openai_messages JSONL export (contains "messages" array).
	if rawMsgs, hasMsgs := fields["messages"]; hasMsgs && !hasKey(fields, "expected_output") && !hasKey(fields, "variables") {
		return parseOpenAIMessagesRow(fields, rawMsgs, lineNum)
	}

	// Format 2: eval_record JSONL export (contains "request_id"/"payload_available" or "output" without native "expected_output").
	if isEvalRecordRow(fields) {
		return parseEvalRecordRow(fields, lineNum)
	}

	// Format 3: OLP native DatasetItemWrite object.
	return parseNativeItemRow(fields, lineNum)
}

func hasKey(m map[string]json.RawMessage, key string) bool {
	_, ok := m[key]
	return ok
}

func isEvalRecordRow(fields map[string]json.RawMessage) bool {
	if hasKey(fields, "expected_output") || hasKey(fields, "variables") {
		return false
	}
	if hasKey(fields, "payload_available") {
		return true
	}
	if hasKey(fields, "request_id") && (hasKey(fields, "output") || hasKey(fields, "input")) {
		return true
	}
	if hasKey(fields, "output") {
		return true
	}
	return false
}

func parseOpenAIMessagesRow(fields map[string]json.RawMessage, rawMsgs json.RawMessage, lineNum int) (DatasetItemWrite, error) {
	if rawAvail, ok := fields["payload_available"]; ok {
		var avail bool
		if err := json.Unmarshal(rawAvail, &avail); err == nil && !avail {
			return DatasetItemWrite{}, fmt.Errorf("line %d: openai_messages record has payload_available=false", lineNum)
		}
	}
	var msgs []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	if err := json.Unmarshal(rawMsgs, &msgs); err != nil {
		return DatasetItemWrite{}, fmt.Errorf("line %d: messages must be a JSON array", lineNum)
	}
	if len(msgs) == 0 {
		return DatasetItemWrite{}, fmt.Errorf("line %d: messages array is empty", lineNum)
	}
	var inputText, expectedText string
	for _, msg := range slices.Backward(msgs) {
		if strings.EqualFold(msg.Role, "assistant") {
			expectedText = reports.RenderMessageContent(msg.Content)
			break
		}
	}
	for _, msg := range slices.Backward(msgs) {
		if strings.EqualFold(msg.Role, "user") {
			inputText = reports.RenderMessageContent(msg.Content)
			break
		}
	}
	if inputText == "" {
		for _, msg := range slices.Backward(msgs) {
			if !strings.EqualFold(msg.Role, "assistant") {
				inputText = reports.RenderMessageContent(msg.Content)
				if inputText != "" {
					break
				}
			}
		}
	}
	meta := extractProvenanceMetadata(fields, "openai_messages")
	return DatasetItemWrite{
		Input:          inputText,
		ExpectedOutput: expectedText,
		Metadata:       meta,
	}, nil
}

func parseEvalRecordRow(fields map[string]json.RawMessage, lineNum int) (DatasetItemWrite, error) {
	if rawAvail, ok := fields["payload_available"]; ok {
		var avail bool
		if err := json.Unmarshal(rawAvail, &avail); err == nil && !avail {
			return DatasetItemWrite{}, fmt.Errorf("line %d: eval_record has payload_available=false", lineNum)
		}
	}
	var inputText string
	if rawInput, ok := fields["input"]; ok {
		inputText = reports.ExtractInputText(rawInput)
	}
	var expectedText string
	if rawOutput, ok := fields["output"]; ok && !bytes.Equal(bytes.TrimSpace(rawOutput), []byte("null")) {
		if err := json.Unmarshal(rawOutput, &expectedText); err != nil {
			expectedText = reports.ExtractInputText(rawOutput)
		}
	}
	meta := extractProvenanceMetadata(fields, "eval_record")
	return DatasetItemWrite{
		Input:          inputText,
		ExpectedOutput: expectedText,
		Metadata:       meta,
	}, nil
}

func parseNativeItemRow(fields map[string]json.RawMessage, lineNum int) (DatasetItemWrite, error) {
	if !hasKey(fields, "input") && !hasKey(fields, "expected_output") && !hasKey(fields, "variables") {
		return DatasetItemWrite{}, fmt.Errorf("line %d: object must contain at least one of input, variables, or expected_output", lineNum)
	}
	var item DatasetItemWrite
	if rawInput, ok := fields["input"]; ok && !bytes.Equal(bytes.TrimSpace(rawInput), []byte("null")) {
		if err := json.Unmarshal(rawInput, &item.Input); err != nil {
			return DatasetItemWrite{}, fmt.Errorf("line %d: input must be a string", lineNum)
		}
	}
	if rawExpected, ok := fields["expected_output"]; ok && !bytes.Equal(bytes.TrimSpace(rawExpected), []byte("null")) {
		if err := json.Unmarshal(rawExpected, &item.ExpectedOutput); err != nil {
			return DatasetItemWrite{}, fmt.Errorf("line %d: expected_output must be a string", lineNum)
		}
	}
	if rawVars, ok := fields["variables"]; ok && !bytes.Equal(bytes.TrimSpace(rawVars), []byte("null")) {
		if err := json.Unmarshal(rawVars, &item.Variables); err != nil {
			return DatasetItemWrite{}, fmt.Errorf("line %d: variables must be a JSON object", lineNum)
		}
	}
	if rawMeta, ok := fields["metadata"]; ok && !bytes.Equal(bytes.TrimSpace(rawMeta), []byte("null")) {
		if err := json.Unmarshal(rawMeta, &item.Metadata); err != nil {
			return DatasetItemWrite{}, fmt.Errorf("line %d: metadata must be a JSON object", lineNum)
		}
	}
	return item, nil
}

func extractProvenanceMetadata(fields map[string]json.RawMessage, defaultSource string) map[string]any {
	meta := map[string]any{"source": defaultSource}
	if rawMeta, ok := fields["metadata"]; ok && !bytes.Equal(bytes.TrimSpace(rawMeta), []byte("null")) {
		var existing map[string]any
		if json.Unmarshal(rawMeta, &existing) == nil {
			maps.Copy(meta, existing)
		}
	}
	for _, key := range []string{"request_id", "trace_id", "route", "model"} {
		if raw, ok := fields[key]; ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			var val string
			if json.Unmarshal(raw, &val) == nil && val != "" {
				meta[key] = val
			}
		}
	}
	return meta
}

func parseCSVItems(raw []byte) ([]DatasetItemWrite, error) {
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = -1

	header, err := reader.Read()
	if err != nil {
		return nil, problem.Invalid("import", fmt.Sprintf("line 1: invalid CSV header: %v", err))
	}
	colIndex := map[string]int{}
	for idx, col := range header {
		name := strings.ToLower(strings.TrimSpace(col))
		if name != "" {
			colIndex[name] = idx
		}
	}
	_, hasInput := colIndex["input"]
	_, hasExpected := colIndex["expected_output"]
	_, hasVars := colIndex["variables"]
	if !hasInput && !hasExpected && !hasVars {
		return nil, problem.Invalid("import", "line 1: CSV header must include at least one of input, expected_output, or variables")
	}

	var items []DatasetItemWrite
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		lineNum, _ := reader.FieldPos(0)
		if lineNum == 0 {
			lineNum = len(items) + 2
		}
		if err != nil {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: invalid CSV row: %v", lineNum, err))
		}
		if len(record) != len(header) {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: expected %d columns, got %d", lineNum, len(header), len(record)))
		}
		var item DatasetItemWrite
		if idx, ok := colIndex["input"]; ok {
			item.Input = record[idx]
		}
		if idx, ok := colIndex["expected_output"]; ok {
			item.ExpectedOutput = record[idx]
		}
		if idx, ok := colIndex["variables"]; ok {
			rawVars := strings.TrimSpace(record[idx])
			if rawVars != "" {
				if err := json.Unmarshal([]byte(rawVars), &item.Variables); err != nil {
					return nil, problem.Invalid("import", fmt.Sprintf("line %d: variables must be a JSON object", lineNum))
				}
			}
		}
		if idx, ok := colIndex["metadata"]; ok {
			rawMeta := strings.TrimSpace(record[idx])
			if rawMeta != "" {
				if err := json.Unmarshal([]byte(rawMeta), &item.Metadata); err != nil {
					return nil, problem.Invalid("import", fmt.Sprintf("line %d: metadata must be a JSON object", lineNum))
				}
			}
		}
		if err := item.Validate(); err != nil {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: %s", lineNum, err.Error()))
		}
		items = append(items, item)
		if len(items) > HardMaxItems {
			return nil, problem.Invalid("import", fmt.Sprintf("line %d: import exceeds maximum of %d items per dataset", lineNum, HardMaxItems))
		}
	}
	return items, nil
}

// ToRequestFilters validates and converts JSON Request Explorer filter fields
// into a project-scoped reports.RequestFilters struct.
func (f ImportLogFilters) ToRequestFilters(p authz.Principal) (reports.RequestFilters, error) {
	projects := reports.OnlyProjects(p.ProjectIDs()...)
	if p.AllProjects {
		projects = reports.AllProjects()
	}
	rf := reports.RequestFilters{
		Route:            trimPtr(f.Route),
		Model:            trimPtr(f.Model),
		Operation:        trimPtr(f.Operation),
		ErrorClass:       trimPtr(f.ErrorClass),
		Search:           trimPtr(f.Search),
		AttributionKey:   trimPtr(f.AttributionKey),
		AttributionValue: trimPtr(f.AttributionValue),
		AttributionMatch: strings.ToLower(strings.TrimSpace(f.AttributionMatch)),
		SessionID:        trimPtr(f.SessionID),
		StatusCode:       f.StatusCode,
		StatusClass:      trimPtr(f.StatusClass),
		CacheResult:      trimPtr(f.CacheResult),
		HasFeedback:      f.HasFeedback,
		FeedbackMin:      f.FeedbackMin,
		FeedbackMax:      f.FeedbackMax,
		HasPayload:       f.HasPayload,
		Projects:         projects,
	}

	if v := trimPtr(f.ProviderID); v != nil {
		if !ids.Valid(*v) {
			return rf, problem.Invalid("provider_id", "Use a valid provider UUID.")
		}
		rf.ProviderID = v
	}
	if v := trimPtr(f.APIKeyID); v != nil {
		if !ids.Valid(*v) {
			return rf, problem.Invalid("api_key_id", "Use a valid API key UUID.")
		}
		rf.APIKey = v
	}
	if v := trimPtr(f.RequestID); v != nil {
		if !ids.Valid(*v) {
			return rf, problem.Invalid("request_id", "Use a valid request UUID.")
		}
		rf.RequestID = v
	}
	if v := trimPtr(f.ProjectID); v != nil {
		if !ids.Valid(*v) {
			return rf, problem.Invalid("project_id", "Use a valid project UUID.")
		}
		if err := p.Project(v, authz.View); err != nil {
			return rf, err
		}
		rf.ProjectID = v
	}
	if v := trimPtr(f.TraceID); v != nil {
		decoded, err := hex.DecodeString(*v)
		if err != nil || len(decoded) != 16 {
			return rf, problem.Invalid("trace_id", "Use a 32-character hexadecimal trace ID.")
		}
		rf.TraceID = decoded
	}
	if v := trimPtr(f.StartedAfter); v != nil {
		ts, err := time.Parse(time.RFC3339Nano, *v)
		if err != nil {
			return rf, problem.Invalid("started_after", "Use an RFC 3339 timestamp for started_after.")
		}
		rf.StartedAfter = &ts
	}
	if v := trimPtr(f.StartedBefore); v != nil {
		ts, err := time.Parse(time.RFC3339Nano, *v)
		if err != nil {
			return rf, problem.Invalid("started_before", "Use an RFC 3339 timestamp for started_before.")
		}
		rf.StartedBefore = &ts
	}
	if rf.StatusClass != nil {
		switch *rf.StatusClass {
		case "2xx", "4xx", "5xx", "errors":
		default:
			return rf, problem.Invalid("status_class", "Use a status_class of 2xx, 4xx, 5xx, or errors.")
		}
	}
	if rf.StatusCode != nil && (*rf.StatusCode < 100 || *rf.StatusCode > 599) {
		return rf, problem.Invalid("status_code", "Use an HTTP status code between 100 and 599.")
	}
	for _, rawAttr := range f.Attribution {
		trimmed := strings.TrimSpace(rawAttr)
		if trimmed == "" {
			continue
		}
		key, val, hasVal := strings.Cut(trimmed, "=")
		key = strings.TrimSpace(key)
		var valPtr *string
		if hasVal {
			v := strings.TrimSpace(val)
			valPtr = &v
		}
		rf.Attributions = append(rf.Attributions, reports.AttributionFilter{Key: key, Value: valPtr})
	}
	if err := rf.Validate(); err != nil {
		return rf, err
	}
	return rf, nil
}

func trimPtr(s *string) *string {
	if s == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*s)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}
