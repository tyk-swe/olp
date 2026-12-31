package param

import (
	"encoding/hex"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage"
)

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// Text treats a blank parameter as absent: a console that clears a
// filter sends an empty value, and filtering on the empty string would return
// an empty page that looks like "no traffic".
func Text(query url.Values, name string) *string {
	value := strings.TrimSpace(query.Get(name))
	if value == "" {
		return nil
	}
	return &value
}

func UUID(query url.Values, name string) (*string, error) {
	raw := Text(query, name)
	if raw == nil {
		return nil, nil
	}
	id, err := ids.Parse(*raw)
	if err != nil {
		return nil, problem.Fail(400, "invalid_filter", "Use a valid identifier for "+name+".")
	}
	return &id, nil
}

func RequiredTime(query url.Values, name string) (time.Time, error) {
	value, err := Time(query, name)
	if err != nil {
		return time.Time{}, err
	}
	if value == nil {
		return time.Time{}, problem.Fail(400, "invalid_range",
			"Give an RFC 3339 "+name+" for the reporting range.")
	}
	return *value, nil
}

func Time(query url.Values, name string) (*time.Time, error) {
	raw := Text(query, name)
	if raw == nil {
		return nil, nil
	}
	value, err := time.Parse(time.RFC3339, *raw)
	if err != nil {
		return nil, problem.Fail(400, "invalid_range", "Use an RFC 3339 timestamp for "+name+".")
	}
	utc := value.UTC()
	return &utc, nil
}

// Status bounds the status filter to the codes a request can actually
// carry, so a typo returns an error instead of an empty page.
func Status(query url.Values) (*int, error) {
	raw := Text(query, "status_code")
	if raw == nil {
		return nil, nil
	}
	status, err := strconv.Atoi(*raw)
	if err != nil || status < 100 || status > 599 {
		return nil, problem.Fail(400, "invalid_filter", "Use an HTTP status code from 100 to 599.")
	}
	return &status, nil
}

// StatusClass validates the preset status filter used by the request explorer.
func StatusClass(query url.Values) (*string, error) {
	raw := Text(query, "status_class")
	if raw == nil {
		return nil, nil
	}
	normalized := strings.ToLower(*raw)
	switch normalized {
	case "errors", "2xx", "4xx", "5xx":
		return &normalized, nil
	default:
		return nil, problem.Fail(400, "invalid_filter", "Use a status_class of errors, 2xx, 4xx, or 5xx.")
	}
}

// CacheResult validates the response-cache outcome filter used by the request explorer.
func CacheResult(query url.Values) (*string, error) {
	raw := Text(query, "cache_result")
	if raw == nil {
		return nil, nil
	}
	normalized := strings.ToLower(*raw)
	switch normalized {
	case "hit", "semantic-hit", "miss", "bypass", "any_hit":
		return &normalized, nil
	default:
		return nil, problem.Fail(400, "invalid_filter", "Use a cache_result of hit, semantic-hit, miss, bypass, or any_hit.")
	}
}

// ParseTraceID decodes a 32-character hexadecimal W3C trace ID into its 16-byte form.
func ParseTraceID(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != 32 {
		return nil, problem.Fail(400, "invalid_filter", "Use a 32-character hexadecimal trace_id.")
	}
	decoded, err := hex.DecodeString(trimmed)
	if err != nil || len(decoded) != 16 {
		return nil, problem.Fail(400, "invalid_filter", "Use a 32-character hexadecimal trace_id.")
	}
	return decoded, nil
}

// TraceID decodes a 32-character hexadecimal W3C trace ID into its 16-byte form.
func TraceID(query url.Values) ([]byte, error) {
	raw := Text(query, "trace_id")
	if raw == nil {
		return nil, nil
	}
	return ParseTraceID(*raw)
}

func Limit(query url.Values) (int, error) {
	raw := Text(query, "limit")
	if raw == nil {
		return 50, nil
	}
	limit, err := strconv.Atoi(*raw)
	if err != nil || limit < 1 || limit > 200 {
		return 0, problem.Fail(400, "invalid_limit", "Use a page size from 1 to 200.")
	}
	return limit, nil
}

func Cursor(query url.Values) (*usage.Cursor, error) {
	raw := Text(query, "cursor")
	if raw == nil {
		return nil, nil
	}
	at, id, err := usage.DecodeCursor(*raw)
	if err != nil {
		return nil, problem.Fail(400, "invalid_cursor", "The cursor is invalid.")
	}
	return &usage.Cursor{At: at, ID: id}, nil
}

// StringCursor parses a timestamp + non-empty string cursor (such as session_id).
func StringCursor(query url.Values) (*usage.Cursor, error) {
	raw := Text(query, "cursor")
	if raw == nil {
		return nil, nil
	}
	at, id, err := usage.DecodeStringCursor(*raw)
	if err != nil {
		return nil, problem.Fail(400, "invalid_cursor", "The cursor is invalid.")
	}
	return &usage.Cursor{At: at, ID: id}, nil
}

// TraceCursor parses a timestamp + 32-character hex trace_id cursor.
func TraceCursor(query url.Values) (*usage.Cursor, error) {
	raw := Text(query, "cursor")
	if raw == nil {
		return nil, nil
	}
	at, id, err := usage.DecodeStringCursor(*raw)
	if err != nil {
		return nil, problem.Fail(400, "invalid_cursor", "The cursor is invalid.")
	}
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) != 16 {
		return nil, problem.Fail(400, "invalid_cursor", "The cursor is invalid.")
	}
	return &usage.Cursor{At: at, ID: strings.ToLower(id)}, nil
}

func RevisionCursor(query url.Values) (*int, error) {
	raw := Text(query, "cursor")
	if raw == nil {
		return nil, nil
	}
	revision, err := strconv.ParseInt(*raw, 10, 32)
	if err != nil || revision < 1 {
		return nil, problem.Fail(400, "invalid_cursor", "The cursor is invalid.")
	}
	return new(int(revision)), nil
}

// Bool parses an optional boolean query parameter ("true" or "false").
func Bool(query url.Values, name string) (*bool, error) {
	raw := Text(query, name)
	if raw == nil {
		return nil, nil
	}
	switch strings.ToLower(*raw) {
	case "true":
		return new(true), nil
	case "false":
		return new(false), nil
	default:
		return nil, problem.Fail(400, "invalid_filter", "Use true or false for "+name+".")
	}
}

// FloatRange parses an optional finite float64 query parameter within [minVal, maxVal].
func FloatRange(query url.Values, name string, minVal, maxVal float64) (*float64, error) {
	raw := Text(query, name)
	if raw == nil {
		return nil, nil
	}
	value, err := strconv.ParseFloat(*raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < minVal || value > maxVal {
		return nil, problem.Fail(400, "invalid_filter", "Use a numeric value from "+strconv.FormatFloat(minVal, 'f', -1, 64)+" to "+strconv.FormatFloat(maxVal, 'f', -1, 64)+" for "+name+".")
	}
	return &value, nil
}
