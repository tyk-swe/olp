package logs

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/usage"
)

const (
	logBodyLimit      = 4 << 20
	logBatchLimit     = 256
	logAttributeLimit = 32
	localPayloadLimit = 1 << 20
)

// LogEntry is a Portkey-compatible external LLM call log payload accepted by
// POST /v1/logs (either as a single JSON object or an array of objects).
type LogEntry struct {
	RequestID      string         `json:"request_id,omitempty"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
	Request        *LogRequest    `json:"request,omitempty"`
	Response       *LogResponse   `json:"response,omitempty"`
	Usage          *LogUsage      `json:"usage,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	BudgetExempt   *bool          `json:"budget_exempt,omitempty"`
}

// LogRequest captures outbound request details of an external LLM call.
type LogRequest struct {
	URL      string          `json:"url,omitempty"`
	Provider string          `json:"provider,omitempty"`
	Method   string          `json:"method,omitempty"`
	Body     json.RawMessage `json:"body,omitempty"`
}

// LogResponse captures response details of an external LLM call.
type LogResponse struct {
	Status        *int            `json:"status,omitempty"`
	Body          json.RawMessage `json:"body,omitempty"`
	Time          any             `json:"time,omitempty"`
	StreamingMode bool            `json:"streamingMode,omitempty"`
	ResponseTime  *int64          `json:"response_time,omitempty"`
}

// LogUsage carries token counts in OpenAI, Anthropic, or OLP field spellings.
type LogUsage struct {
	InputTokens              *int64               `json:"input_tokens,omitempty"`
	OutputTokens             *int64               `json:"output_tokens,omitempty"`
	PromptTokens             *int64               `json:"prompt_tokens,omitempty"`
	CompletionTokens         *int64               `json:"completion_tokens,omitempty"`
	CachedInputTokens        *int64               `json:"cached_input_tokens,omitempty"`
	CacheReadInputTokens     *int64               `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int64               `json:"cache_creation_input_tokens,omitempty"`
	CacheWriteInputTokens    *int64               `json:"cache_write_input_tokens,omitempty"`
	PromptTokensDetails      *promptTokensDetails `json:"prompt_tokens_details,omitempty"`
	InputTokensDetails       *inputTokensDetails  `json:"input_tokens_details,omitempty"`

	raw json.RawMessage
}

type promptTokensDetails struct {
	CachedTokens     *int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
}

type inputTokensDetails struct {
	CachedTokens     *int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
}

// UnmarshalJSON decodes known LogUsage fields while retaining the raw JSON so
// provider-specific usage decoders can inspect nested or vendor-specific fields.
func (u *LogUsage) UnmarshalJSON(data []byte) error {
	type alias LogUsage
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*u = LogUsage(decoded)
	u.raw = bytes.Clone(bytes.TrimSpace(data))
	return nil
}

func (u *LogUsage) hasOLPShorthand() bool {
	return u != nil && (u.CachedInputTokens != nil || u.CacheWriteInputTokens != nil)
}

type parsedMetadata struct {
	organization string
	user         string
	traceID      string
	spanID       string
	spanName     string
	parentSpanID string
	attribution  map[string]string
}

type parsedEntry struct {
	idempotencyKey string
	provider       string
	routeSlug      string
	operation      string
	surface        string
	wireFormat     wire.Format
	model          string
	statusCode     *int
	errorClass     *string
	streaming      bool
	startedAt      time.Time
	completedAt    time.Time
	latencyMS      int64
	budgetExempt   bool
	usage          usage.AttemptUsage
	metadata       parsedMetadata
	requestBody    json.RawMessage
	responseBody   json.RawMessage
}

func decodeEntries(body []byte) ([]LogEntry, bool, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, false, errors.New("log payload is empty")
	}
	switch trimmed[0] {
	case '[':
		var entries []LogEntry
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, true, errors.New("log batch JSON is invalid")
		}
		if len(entries) == 0 {
			return nil, true, errors.New("log batch must contain at least one entry")
		}
		if len(entries) > logBatchLimit {
			return nil, true, fmt.Errorf("log batch exceeds the maximum of %d entries", logBatchLimit)
		}
		return entries, true, nil
	case '{':
		var entry LogEntry
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			return nil, false, errors.New("log entry JSON is invalid")
		}
		return []LogEntry{entry}, false, nil
	default:
		return nil, false, errors.New("log payload must be a JSON object or array")
	}
}

func parseEntry(entry LogEntry, headerIdempotencyKey, headerRequestID string, now time.Time) (parsedEntry, error) {
	var out parsedEntry

	// Idempotency key & explicit request ID
	rawReqID := strings.TrimSpace(entry.RequestID)
	if rawReqID == "" {
		rawReqID = strings.TrimSpace(headerRequestID)
	}
	if rawReqID != "" {
		parsed, err := uuid.Parse(rawReqID)
		if err != nil {
			return parsedEntry{}, errors.New("request_id must be a valid UUID")
		}
		out.idempotencyKey = "req:" + parsed.String()
	}

	rawIdemp := strings.TrimSpace(entry.IdempotencyKey)
	if rawIdemp == "" {
		rawIdemp = strings.TrimSpace(headerIdempotencyKey)
	}
	if len(rawIdemp) > 200 {
		return parsedEntry{}, errors.New("idempotency_key is too long")
	}
	if rawIdemp != "" {
		out.idempotencyKey = "key:" + rawIdemp
	}

	// Request details
	var reqURL string
	if entry.Request != nil {
		out.provider = strings.TrimSpace(entry.Request.Provider)
		reqURL = strings.TrimSpace(entry.Request.URL)
		out.requestBody = trimRawJSON(entry.Request.Body)
	}

	// Response details
	if entry.Response != nil {
		if entry.Response.Status != nil {
			s := *entry.Response.Status
			if s < 100 || s > 599 {
				return parsedEntry{}, errors.New("response status must be between 100 and 599")
			}
			out.statusCode = &s
		}
		out.responseBody = trimRawJSON(entry.Response.Body)
		out.streaming = entry.Response.StreamingMode
		if entry.Response.ResponseTime != nil {
			if *entry.Response.ResponseTime < 0 || *entry.Response.ResponseTime > math.MaxInt32 {
				return parsedEntry{}, errors.New("response_time is out of range")
			}
			out.latencyMS = *entry.Response.ResponseTime
		}
	}

	if out.statusCode != nil && *out.statusCode >= 400 {
		ec := fmt.Sprintf("upstream_%d", *out.statusCode)
		out.errorClass = &ec
	}

	completedAt, err := parseTimestamp(entry.Response, now)
	if err != nil {
		return parsedEntry{}, err
	}
	if completedAt.Before(now.AddDate(0, 0, -usage.ReplayHorizonDays)) || completedAt.After(now.Add(usage.FutureSkewMinutes*time.Minute)) {
		return parsedEntry{}, errOutsideWindow
	}
	out.completedAt = completedAt
	out.startedAt = completedAt.Add(-time.Duration(out.latencyMS) * time.Millisecond)

	// Budget exemption defaults to true for external logs.
	out.budgetExempt = true
	if entry.BudgetExempt != nil {
		out.budgetExempt = *entry.BudgetExempt
	}

	// Metadata and attribution
	meta, err := extractMetadata(entry.Metadata)
	if err != nil {
		return parsedEntry{}, err
	}
	out.metadata = meta

	// Derived routing/model/operation/surface/wire-format fields
	out.model = inferModel(out.requestBody, out.responseBody)
	out.operation = inferOperation(reqURL)
	out.surface = inferSurface(out.provider, reqURL)
	out.wireFormat = inferWireFormat(out.surface, reqURL, out.responseBody)
	out.routeSlug = externalRouteSlug(out.provider)

	// Usage quantities and evidence
	attemptUsage, err := extractUsageForFormat(out.wireFormat, out.operation, entry.Usage, out.responseBody, out.statusCode)
	if err != nil {
		return parsedEntry{}, err
	}
	out.usage = attemptUsage

	return out, nil
}

func trimRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}

func parseTimestamp(resp *LogResponse, fallback time.Time) (time.Time, error) {
	if resp == nil || resp.Time == nil {
		return fallback.UTC(), nil
	}
	switch v := resp.Time.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return fallback.UTC(), nil
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), nil
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC(), nil
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return unixTimestamp(n), nil
		}
		return time.Time{}, errors.New("response.time is not a valid timestamp")
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return time.Time{}, errors.New("response.time is invalid")
		}
		return unixTimestamp(int64(v)), nil
	default:
		return time.Time{}, errors.New("response.time has unsupported type")
	}
}

func unixTimestamp(n int64) time.Time {
	// Heuristic: values >= 1e12 are Unix milliseconds; smaller values are Unix seconds.
	if n >= 1_000_000_000_000 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

func extractMetadata(raw map[string]any) (parsedMetadata, error) {
	var m parsedMetadata
	if len(raw) == 0 {
		return m, nil
	}
	attrs := make(map[string]string)
	for k, v := range raw {
		if v == nil {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		val, ok := scalarString(v)
		if !ok {
			continue
		}
		switch key {
		case "organization":
			m.organization = val
			attrs["organization"] = val
		case "user":
			m.user = val
		case "traceId", "trace_id":
			normalized, err := normalizeHexID(val, 16)
			if err != nil {
				return parsedMetadata{}, errors.New("metadata.traceId must be a 32-character non-zero hex string")
			}
			m.traceID = normalized
		case "spanId", "span_id":
			normalized, err := normalizeHexID(val, 8)
			if err != nil {
				return parsedMetadata{}, errors.New("metadata.spanId must be a 16-character non-zero hex string")
			}
			m.spanID = normalized
		case "parentSpanId", "parent_span_id":
			if val != "" {
				normalized, err := normalizeHexID(val, 8)
				if err != nil {
					return parsedMetadata{}, errors.New("metadata.parentSpanId must be a 16-character non-zero hex string")
				}
				m.parentSpanID = normalized
			}
		case "spanName", "span_name":
			if len(val) > 256 {
				return parsedMetadata{}, errors.New("metadata.spanName is too long")
			}
			m.spanName = val
		default:
			if len(attrs) >= logAttributeLimit {
				return parsedMetadata{}, fmt.Errorf("metadata exceeds the maximum of %d attribution keys", logAttributeLimit)
			}
			attrs[key] = val
		}
	}
	if len(attrs) > 0 {
		if err := attribution.Validate(attrs); err != nil {
			return parsedMetadata{}, fmt.Errorf("metadata attribution is invalid: %w", err)
		}
		m.attribution = attrs
	}
	return m, nil
}

func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), true
	case float64:
		if math.Trunc(x) == x {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	default:
		return "", false
	}
}

func normalizeHexID(raw string, byteLen int) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != byteLen*2 {
		return "", errors.New("invalid hex length")
	}
	decoded, err := hex.DecodeString(s)
	if err != nil || len(decoded) != byteLen {
		return "", errors.New("invalid hex")
	}
	allZero := true
	for _, b := range decoded {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return "", errors.New("zero identifier")
	}
	return s, nil
}

func extractUsage(top *LogUsage, responseBody json.RawMessage, statusCode *int) (usage.AttemptUsage, error) {
	return extractUsageForFormat("", "generation", top, responseBody, statusCode)
}

func extractUsageForFormat(format wire.Format, operation string, top *LogUsage, responseBody json.RawMessage, statusCode *int) (usage.AttemptUsage, error) {
	u := top
	var rawUsage json.RawMessage
	if top != nil {
		rawUsage = trimRawJSON(top.raw)
	} else if len(responseBody) > 0 {
		var wrapper struct {
			Usage         json.RawMessage `json:"usage"`
			UsageMetadata json.RawMessage `json:"usageMetadata"`
		}
		if err := json.Unmarshal(responseBody, &wrapper); err == nil {
			rawUsage = trimRawJSON(wrapper.Usage)
			if len(rawUsage) == 0 && (format == wire.Gemini || format == wire.GeminiStream) {
				rawUsage = trimRawJSON(wrapper.UsageMetadata)
			}
			if len(rawUsage) > 0 {
				var parsed LogUsage
				if err := json.Unmarshal(rawUsage, &parsed); err == nil {
					u = &parsed
				}
			}
		}
	}

	// Delegate provider-formatted usage objects to the canonical protocol codecs
	// unless OLP shorthand fields are present (which are outside provider schemas).
	if len(rawUsage) > 0 && format != "" && !u.hasOLPShorthand() {
		decoded, err := protocols.DecodeUsage(format, rawUsage)
		if err != nil {
			return usage.AttemptUsage{}, errors.New("usage payload is invalid")
		}
		if decoded != nil {
			attemptUsage := usage.ObservedAttemptUsage(decoded, true, operation)
			if _, err := usage.ValidateUsage(&attemptUsage, 0); err != nil {
				return usage.AttemptUsage{}, errors.New("usage token counts violate subset invariants")
			}
			return attemptUsage, nil
		}
	}

	var q usage.UsageQuantities
	if u != nil {
		q.InputTokens = firstNonNil(u.InputTokens, u.PromptTokens)
		q.OutputTokens = firstNonNil(u.OutputTokens, u.CompletionTokens)
		var promptDetailsCached, promptDetailsWrite *int64
		if u.PromptTokensDetails != nil {
			promptDetailsCached = u.PromptTokensDetails.CachedTokens
			promptDetailsWrite = u.PromptTokensDetails.CacheWriteTokens
		}
		var inputDetailsCached, inputDetailsWrite *int64
		if u.InputTokensDetails != nil {
			inputDetailsCached = u.InputTokensDetails.CachedTokens
			inputDetailsWrite = u.InputTokensDetails.CacheWriteTokens
		}
		q.CachedInputTokens = firstNonNil(u.CachedInputTokens, u.CacheReadInputTokens, inputDetailsCached, promptDetailsCached)
		q.CacheWriteInputTokens = firstNonNil(u.CacheWriteInputTokens, u.CacheCreationInputTokens, inputDetailsWrite, promptDetailsWrite)
	}

	hasTokens := q.InputTokens != nil || q.OutputTokens != nil || q.CachedInputTokens != nil || q.CacheWriteInputTokens != nil
	if hasTokens {
		for _, v := range []*int64{q.InputTokens, q.OutputTokens, q.CachedInputTokens, q.CacheWriteInputTokens} {
			if v != nil && *v < 0 {
				return usage.AttemptUsage{}, errors.New("usage token counts must be non-negative")
			}
		}
		// Anthropic reports input_tokens excluding cache_read and cache_creation tokens,
		// so unconditionally add them into InputTokens when Anthropic cache fields are present.
		if u != nil && u.InputTokens != nil && (u.CacheReadInputTokens != nil || u.CacheCreationInputTokens != nil) {
			total := *q.InputTokens
			var cached, write int64
			if q.CachedInputTokens != nil {
				cached = *q.CachedInputTokens
			}
			if q.CacheWriteInputTokens != nil {
				write = *q.CacheWriteInputTokens
			}
			if cached > math.MaxInt64-total || write > math.MaxInt64-total-cached {
				return usage.AttemptUsage{}, errors.New("usage token counts overflow")
			}
			adjusted := total + cached + write
			q.InputTokens = &adjusted
		}
		attemptUsage := usage.AttemptUsage{
			UsageQuantities: q,
			Evidence:        usage.EvidenceFrom(true, true, false),
		}
		if _, err := usage.ValidateUsage(&attemptUsage, 0); err != nil {
			return usage.AttemptUsage{}, errors.New("usage token counts violate subset invariants")
		}
		return attemptUsage, nil
	}

	// No token counts supplied: 2xx calls are billing-uncertain; errors are not billable.
	if statusCode == nil || (*statusCode >= 200 && *statusCode <= 299) {
		return usage.AttemptUsage{Evidence: usage.EvidenceFrom(false, false, true)}, nil
	}
	return usage.AttemptUsage{Evidence: usage.EvidenceFrom(false, true, false)}, nil
}

func firstNonNil(values ...*int64) *int64 {
	for _, v := range values {
		if v != nil {
			cp := *v
			return &cp
		}
	}
	return nil
}

func inferModel(reqBody, respBody json.RawMessage) string {
	for _, body := range []json.RawMessage{respBody, reqBody} {
		if len(body) == 0 {
			continue
		}
		var doc struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &doc); err == nil {
			if m := strings.TrimSpace(doc.Model); m != "" {
				if len(m) > 512 {
					return m[:512]
				}
				return m
			}
		}
	}
	return "unknown"
}

func inferOperation(rawURL string) string {
	path := strings.ToLower(rawURL)
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		path = strings.ToLower(u.Path)
	}
	switch {
	case strings.Contains(path, "/embeddings"):
		return "embeddings"
	case strings.Contains(path, "/moderations"):
		return "moderation"
	case strings.Contains(path, "/rerank"):
		return "rerank"
	case strings.Contains(path, "/images/generations"):
		return "image_generation"
	case strings.Contains(path, "/images/edits"):
		return "image_edit"
	case strings.Contains(path, "/audio/speech"):
		return "speech"
	case strings.Contains(path, "/audio/transcriptions"):
		return "transcription"
	case strings.Contains(path, "/audio/translations"):
		return "translation"
	default:
		return "generation"
	}
}

func inferSurface(provider, rawURL string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	u := strings.ToLower(strings.TrimSpace(rawURL))
	switch {
	case strings.Contains(p, "anthropic") || strings.Contains(u, "anthropic.com") || strings.Contains(u, "/v1/messages"):
		return "anthropic"
	case strings.Contains(p, "gemini") || strings.Contains(p, "google") || strings.Contains(u, "generativelanguage.googleapis.com"):
		return "gemini"
	case strings.Contains(p, "bedrock") || strings.Contains(u, "bedrock-runtime"):
		return "bedrock"
	default:
		return "openai"
	}
}

func inferWireFormat(surface, rawURL string, responseBody json.RawMessage) wire.Format {
	switch surface {
	case "anthropic":
		return wire.Anthropic
	case "gemini":
		return wire.Gemini
	case "bedrock":
		return wire.Bedrock
	default:
		if strings.Contains(strings.ToLower(rawURL), "/responses") || looksLikeResponsesBody(responseBody) {
			return wire.Responses
		}
		return wire.Chat
	}
}

func looksLikeResponsesBody(responseBody json.RawMessage) bool {
	if len(responseBody) == 0 {
		return false
	}
	var probe struct {
		Object  string          `json:"object"`
		Output  json.RawMessage `json:"output"`
		Choices json.RawMessage `json:"choices"`
	}
	if err := json.Unmarshal(responseBody, &probe); err != nil {
		return false
	}
	if len(trimRawJSON(probe.Choices)) > 0 {
		return false
	}
	if probe.Object == "response" {
		return true
	}
	out := bytes.TrimSpace(probe.Output)
	return len(out) > 0 && out[0] == '['
}

func externalRouteSlug(provider string) string {
	cleaned := sanitizeSlugSegment(provider)
	if cleaned == "" {
		return "external"
	}
	slug := "external/" + cleaned
	if len(slug) > 64 {
		slug = slug[:64]
	}
	return slug
}

func sanitizeSlugSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		case unicode.IsSpace(r) || r == '/':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}
