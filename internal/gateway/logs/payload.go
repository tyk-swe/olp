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
	Headers  map[string]any  `json:"headers,omitempty"`
	Method   string          `json:"method,omitempty"`
	Body     json.RawMessage `json:"body,omitempty"`
}

// LogResponse captures response details of an external LLM call.
type LogResponse struct {
	Status        *int            `json:"status,omitempty"`
	Headers       map[string]any  `json:"headers,omitempty"`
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
}

type promptTokensDetails struct {
	CachedTokens *int64 `json:"cached_tokens,omitempty"`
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
	explicitRequestID string
	idempotencyKey    string
	provider          string
	routeSlug         string
	operation         string
	surface           string
	model             string
	statusCode        *int
	errorClass        *string
	streaming         bool
	startedAt         time.Time
	completedAt       time.Time
	latencyMS         int64
	budgetExempt      bool
	usage             usage.AttemptUsage
	metadata          parsedMetadata
	requestHeaders    map[string]string
	responseHeaders   map[string]string
	requestBody       json.RawMessage
	responseBody      json.RawMessage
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
		out.explicitRequestID = parsed.String()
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
	} else if out.explicitRequestID != "" {
		out.idempotencyKey = "req:" + out.explicitRequestID
	}

	// Request details
	var reqURL string
	if entry.Request != nil {
		out.provider = strings.TrimSpace(entry.Request.Provider)
		reqURL = strings.TrimSpace(entry.Request.URL)
		out.requestHeaders = sanitizeHeaders(entry.Request.Headers)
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
		out.responseHeaders = sanitizeHeaders(entry.Response.Headers)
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

	// Derived routing/model/operation/surface fields
	out.model = inferModel(out.requestBody, out.responseBody)
	out.operation = inferOperation(reqURL)
	out.surface = inferSurface(out.provider, reqURL)
	out.routeSlug = externalRouteSlug(out.provider)

	// Usage quantities and evidence
	attemptUsage, err := extractUsage(entry.Usage, out.responseBody, out.statusCode)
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
	u := top
	if u == nil && len(responseBody) > 0 {
		var wrapper struct {
			Usage *LogUsage `json:"usage"`
		}
		if err := json.Unmarshal(responseBody, &wrapper); err == nil && wrapper.Usage != nil {
			u = wrapper.Usage
		}
	}

	var q usage.UsageQuantities
	if u != nil {
		q.InputTokens = firstNonNil(u.InputTokens, u.PromptTokens)
		q.OutputTokens = firstNonNil(u.OutputTokens, u.CompletionTokens)
		var detailsCached *int64
		if u.PromptTokensDetails != nil {
			detailsCached = u.PromptTokensDetails.CachedTokens
		}
		q.CachedInputTokens = firstNonNil(u.CachedInputTokens, u.CacheReadInputTokens, detailsCached)
		q.CacheWriteInputTokens = firstNonNil(u.CacheWriteInputTokens, u.CacheCreationInputTokens)
	}

	hasTokens := q.InputTokens != nil || q.OutputTokens != nil || q.CachedInputTokens != nil || q.CacheWriteInputTokens != nil
	if hasTokens {
		for _, v := range []*int64{q.InputTokens, q.OutputTokens, q.CachedInputTokens, q.CacheWriteInputTokens} {
			if v != nil && *v < 0 {
				return usage.AttemptUsage{}, errors.New("usage token counts must be non-negative")
			}
		}
		// Ensure input_tokens is at least cached + cache_write so subset invariants hold
		// (Anthropic reports input_tokens excluding cache_read/cache_creation).
		if u != nil && u.InputTokens != nil && (u.CacheReadInputTokens != nil || u.CacheCreationInputTokens != nil) {
			total := *q.InputTokens
			var cached, write int64
			if q.CachedInputTokens != nil {
				cached = *q.CachedInputTokens
			}
			if q.CacheWriteInputTokens != nil {
				write = *q.CacheWriteInputTokens
			}
			if cached+write > total {
				adjusted := total + cached + write
				q.InputTokens = &adjusted
			}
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

func inferWireFormat(surface, rawURL string) wire.Format {
	switch surface {
	case "anthropic":
		return wire.Anthropic
	case "gemini":
		return wire.Gemini
	case "bedrock":
		return wire.Bedrock
	default:
		if strings.Contains(strings.ToLower(rawURL), "/responses") {
			return wire.Responses
		}
		return wire.Chat
	}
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

// sanitizeHeaders strips raw provider credentials and sensitive authentication
// headers so secrets are never persisted or forwarded.
func sanitizeHeaders(headers map[string]any) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		name := strings.TrimSpace(k)
		if name == "" || isSensitiveHeader(name) {
			continue
		}
		if val, ok := scalarString(v); ok && val != "" {
			out[strings.ToLower(name)] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isSensitiveHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "authorization", "proxy-authorization", "x-api-key", "api-key",
		"x-goog-api-key", "x-portkey-api-key", "cookie", "set-cookie",
		"x-auth-token", "x-amz-security-token", "x-amz-signature":
		return true
	}
	for _, needle := range []string{"secret", "token", "key", "password", "credential", "authorization"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
