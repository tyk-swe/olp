package usage

import (
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var errMalformedCursor = errors.New("malformed cursor")

// EncodeCursor renders the position of one row in a list ordered by timestamp
// and identifier. The cursor is opaque on purpose: it is a resume token, not an
// offset, so a page stays stable while rows are inserted ahead of it.
func EncodeCursor(at time.Time, id string) string {
	return EncodeStringCursor(at, id)
}

// EncodeStringCursor renders a timestamp and arbitrary non-empty string
// tie-breaker as an opaque cursor token.
func EncodeStringCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

// DecodeStringCursor reads a cursor produced by EncodeStringCursor without
// requiring the tie-breaker identifier to be a UUID.
func DecodeStringCursor(s string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, "", errMalformedCursor
	}
	timestamp, id, found := strings.Cut(string(raw), "|")
	if !found || id == "" {
		return time.Time{}, "", errMalformedCursor
	}
	at, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return time.Time{}, "", errMalformedCursor
	}
	return at.UTC(), id, nil
}

// DecodeCursor reads a cursor produced by EncodeCursor. A cursor that was
// tampered with, truncated or invented is rejected rather than clamped: it
// would otherwise silently page from somewhere the caller never asked for.
func DecodeCursor(s string) (time.Time, string, error) {
	at, id, err := DecodeStringCursor(s)
	if err != nil {
		return time.Time{}, "", errMalformedCursor
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return time.Time{}, "", errMalformedCursor
	}
	return at, parsed.String(), nil
}

// Cursor is a position in a list ordered by timestamp and identifier.
type Cursor struct {
	At time.Time
	ID string
}
