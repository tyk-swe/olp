package httpkit

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	MaxSearchQueryLength = 200
	installationSentinel = "installation"
)

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func EscapeLikePattern(raw string) string {
	return "%" + likeEscaper.Replace(raw) + "%"
}

func OptionalSearchPattern(raw, field string) (*string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > MaxSearchQueryLength {
		return nil, problem.Invalid(field, "Use a search query of at most 200 characters.")
	}
	pattern := EscapeLikePattern(trimmed)
	return &pattern, nil
}

type ProjectScopeFilter struct {
	ProjectID        *string
	InstallationOnly bool
}

func OptionalProjectScope(raw, field string) (ProjectScopeFilter, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ProjectScopeFilter{}, nil
	}
	if strings.EqualFold(trimmed, installationSentinel) {
		return ProjectScopeFilter{InstallationOnly: true}, nil
	}
	id, err := uuid.Parse(trimmed)
	if err != nil {
		return ProjectScopeFilter{}, problem.Invalid(field, "Use a project UUID or installation.")
	}
	canonical := id.String()
	return ProjectScopeFilter{ProjectID: &canonical}, nil
}

func OptionalUUID(raw, field, message string) (*uuid.UUID, error) {
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, problem.Invalid(field, message)
	}
	return &id, nil
}

func OptionalTime(raw, field string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, problem.Invalid(field, "Use an RFC 3339 timestamp.")
	}
	return &at, nil
}

func OptionalEnum[T any](raw, field, message string, parse func(string) (T, bool)) (*T, error) {
	if raw == "" {
		return nil, nil
	}
	value, ok := parse(raw)
	if !ok {
		return nil, problem.Invalid(field, message)
	}
	return &value, nil
}

func pageLimit(raw, message string) (int, error) {
	if raw == "" {
		return 50, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > 200 {
		return 0, problem.Invalid("limit", message)
	}
	return limit, nil
}

type TimeUUIDCursor struct {
	At time.Time
	ID uuid.UUID
}

func FormatTimeUUIDCursor(at time.Time, id string) string {
	return at.UTC().Format(time.RFC3339Nano) + "|" + id
}

func ParseUUIDCursor[T any](raw string, parse func(string) (T, error)) (T, uuid.UUID, error) {
	head, tail, ok := strings.Cut(raw, "|")
	value, valueErr := parse(head)
	id, idErr := uuid.Parse(tail)
	if !ok || valueErr != nil || idErr != nil {
		return value, uuid.Nil, errors.New("invalid composite cursor")
	}
	return value, id, nil
}

type TimeUUIDPagination struct {
	Limit  int
	Cursor *TimeUUIDCursor
}

func TimeUUIDPage(r *http.Request) (TimeUUIDPagination, error) {
	query := r.URL.Query()
	limit, err := pageLimit(query.Get("limit"), "Page size must be between 1 and 200.")
	if err != nil {
		return TimeUUIDPagination{}, err
	}
	raw := query.Get("cursor")
	if raw == "" {
		return TimeUUIDPagination{Limit: limit}, nil
	}
	at, id, err := ParseUUIDCursor(raw, func(value string) (time.Time, error) {
		return time.Parse(time.RFC3339Nano, value)
	})
	if err != nil {
		return TimeUUIDPagination{}, problem.Fail(http.StatusBadRequest, "invalid_cursor", "The page cursor is malformed; restart the listing.")
	}
	return TimeUUIDPagination{Limit: limit, Cursor: &TimeUUIDCursor{At: at, ID: id}}, nil
}
