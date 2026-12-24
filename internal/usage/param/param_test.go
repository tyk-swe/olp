package param

import (
	"errors"
	"net/url"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestRevisionCursor(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"abc", "0", "-3", "2147483648"} {
		_, err := RevisionCursor(url.Values{"cursor": {raw}})
		problem, ok := errors.AsType[*problem.Problem](err)
		if !ok || problem.Status != 400 || problem.Code != "invalid_cursor" {
			t.Fatalf("cursor %q error = %v, want 400 invalid_cursor", raw, err)
		}
	}
	if before, err := RevisionCursor(url.Values{"cursor": {" "}}); before != nil || err != nil {
		t.Fatalf("blank cursor = %v, %v, want absent", before, err)
	}
	if before, err := RevisionCursor(url.Values{"cursor": {"7"}}); err != nil || before == nil || *before != 7 {
		t.Fatalf("cursor 7 = %v, %v", before, err)
	}
}

func TestStatusClass(t *testing.T) {
	t.Parallel()
	if got, err := StatusClass(url.Values{}); err != nil || got != nil {
		t.Fatalf("absent status_class = %v, %v, want nil", got, err)
	}
	for _, tc := range []struct {
		raw, want string
	}{
		{"errors", "errors"},
		{"ERRORS", "errors"},
		{"2xx", "2xx"},
		{"4XX", "4xx"},
		{"5xx", "5xx"},
	} {
		got, err := StatusClass(url.Values{"status_class": {tc.raw}})
		if err != nil || got == nil || *got != tc.want {
			t.Fatalf("status_class %q = %v, %v, want %q", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"1xx", "3xx", "all", "500"} {
		_, err := StatusClass(url.Values{"status_class": {bad}})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("status_class %q error = %v, want 400 invalid_filter", bad, err)
		}
	}
}

func TestTraceID(t *testing.T) {
	t.Parallel()
	if got, err := TraceID(url.Values{}); err != nil || got != nil {
		t.Fatalf("absent trace_id = %v, %v, want nil", got, err)
	}
	got, err := TraceID(url.Values{"trace_id": {" 0123456789abcdefABCDEF0123456789 "}})
	if err != nil || len(got) != 16 || got[0] != 0x01 || got[15] != 0x89 {
		t.Fatalf("valid trace_id = %x, %v", got, err)
	}
	for _, bad := range []string{"short", "0123456789abcdef0123456789abcdeg", "0123456789abcdef0123456789abcdef00"} {
		_, err := TraceID(url.Values{"trace_id": {bad}})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("trace_id %q error = %v, want 400 invalid_filter", bad, err)
		}
	}
}
