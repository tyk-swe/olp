package reports

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestValidateDeniedFields(t *testing.T) {
	t.Run("deduplicates and sorts valid fields", func(t *testing.T) {
		got, err := ValidateDeniedFields([]string{" output ", "input", "output", "end_user_digest", ""})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"end_user_digest", "input", "output"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("rejects unknown fields with 400", func(t *testing.T) {
		_, err := ValidateDeniedFields([]string{"input", "not_a_real_column", "also_bad"})
		var p *problem.Problem
		if !errors.As(err, &p) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if p.Status != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", p.Status)
		}
		if !strings.Contains(p.Detail, "also_bad") || !strings.Contains(p.Detail, "not_a_real_column") {
			t.Fatalf("detail = %q, expected unknown field names", p.Detail)
		}
	})
}

func TestParseFieldsQuery(t *testing.T) {
	got := ParseFieldsQuery([]string{"request_id, route", " status_code , ", "input_tokens"})
	want := []string{"request_id", "route", "status_code", "input_tokens"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestResolveExportFields(t *testing.T) {
	t.Run("default CSV omits denied fields", func(t *testing.T) {
		got, err := ResolveExportFields(ExportFormatCSV, "", nil, []string{"end_user_digest", "session_id"}, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if slices.Contains(got, "end_user_digest") || slices.Contains(got, "session_id") {
			t.Fatalf("denied fields leaked into default CSV fields: %v", got)
		}
		if len(got) != len(DefaultCSVFields)-2 {
			t.Fatalf("len(got) = %d, want %d", len(got), len(DefaultCSVFields)-2)
		}
	})

	t.Run("explicit CSV subset preserves caller order and deduplicates", func(t *testing.T) {
		got, err := ResolveExportFields(ExportFormatCSV, "", []string{"route", "request_id", "route", "status_code"}, nil, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"route", "request_id", "status_code"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("explicit denied field returns 400 naming restricted fields", func(t *testing.T) {
		_, err := ResolveExportFields(ExportFormatJSONL, JSONLFormatEvalRecord, []string{"request_id", "input", "output"}, []string{"input", "output"}, true)
		var p *problem.Problem
		if !errors.As(err, &p) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if p.Status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", p.Status)
		}
		if !strings.Contains(p.Detail, "input") || !strings.Contains(p.Detail, "output") {
			t.Fatalf("detail = %q, expected denied field names", p.Detail)
		}
	})

	t.Run("explicit payload field without ReadPayloads returns 403", func(t *testing.T) {
		_, err := ResolveExportFields(ExportFormatJSONL, JSONLFormatOpenAIMessages, []string{"request_id", "messages"}, nil, false)
		var p *problem.Problem
		if !errors.As(err, &p) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if p.Status != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", p.Status)
		}
		if !strings.Contains(p.Detail, "messages") {
			t.Fatalf("detail = %q, expected payload field name", p.Detail)
		}
	})

	t.Run("explicit unknown field returns 400", func(t *testing.T) {
		_, err := ResolveExportFields(ExportFormatCSV, "", []string{"request_id", "messages"}, nil, true)
		var p *problem.Problem
		if !errors.As(err, &p) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if p.Status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", p.Status)
		}
	})
}

func TestRequestCSVWithFieldsProjectionAndSanitization(t *testing.T) {
	statusCode := int32(200)
	errClass := "+cmd('calc')"
	sessionID := "=HYPERLINK(\"http://evil.example\")"
	items := []RequestExportRow{
		{
			RequestListItem: RequestListItem{
				ID:         "req-1",
				Route:      "=SUM(A1:A2)",
				Operation:  "chat.completions",
				StartedAt:  time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC),
				StatusCode: &statusCode,
				ErrorClass: &errClass,
				SessionID:  &sessionID,
			},
		},
	}

	raw, err := RequestCSVWithFields(items, []string{"route", "request_id", "error_class", "session_id", "status_code"})
	if err != nil {
		t.Fatalf("RequestCSVWithFields error: %v", err)
	}
	records, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 rows (header + 1 data), got %d", len(records))
	}
	wantHeader := []string{"route", "request_id", "error_class", "session_id", "status_code"}
	if !slices.Equal(records[0], wantHeader) {
		t.Fatalf("header = %v, want %v", records[0], wantHeader)
	}
	// Every formula-triggering cell must be neutralized with a leading apostrophe.
	if !strings.HasPrefix(records[1][0], "'=") {
		t.Fatalf("route cell not sanitized: %q", records[1][0])
	}
	if records[1][1] != "req-1" {
		t.Fatalf("request_id = %q, want req-1", records[1][1])
	}
	if !strings.HasPrefix(records[1][2], "'+") {
		t.Fatalf("error_class cell not sanitized: %q", records[1][2])
	}
	if !strings.HasPrefix(records[1][3], "'=") {
		t.Fatalf("session_id cell not sanitized: %q", records[1][3])
	}
	if records[1][4] != "200" {
		t.Fatalf("status_code = %q, want 200", records[1][4])
	}
}

func TestWriteRequestJSONLRowProjection(t *testing.T) {
	statusCode := int32(200)
	model := "gpt-4o"
	output := "Hello there!"
	row := RequestJSONLRow{
		RequestListItem: RequestListItem{
			ID:         "req-42",
			Route:      "/v1/chat/completions",
			Operation:  "chat.completions",
			StartedAt:  time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC),
			StatusCode: &statusCode,
		},
		Model:            &model,
		PayloadAvailable: true,
		Input:            json.RawMessage(`{"messages":[{"role":"user","content":"Hi"}]}`),
		Output:           &output,
	}

	t.Run("eval_record projected subset", func(t *testing.T) {
		var buf bytes.Buffer
		if err := WriteRequestJSONLRow(&buf, row, JSONLFormatEvalRecord, []string{"request_id", "model", "status_code"}); err != nil {
			t.Fatalf("WriteRequestJSONLRow error: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &decoded); err != nil {
			t.Fatalf("invalid json: %v (%s)", err, buf.String())
		}
		if len(decoded) != 3 {
			t.Fatalf("expected 3 fields, got %v", decoded)
		}
		if decoded["request_id"] != "req-42" || decoded["model"] != "gpt-4o" || decoded["status_code"] != float64(200) {
			t.Fatalf("unexpected decoded row: %v", decoded)
		}
		if _, hasInput := decoded["input"]; hasInput {
			t.Fatalf("unexpected input field in projected row: %v", decoded)
		}
	})

	t.Run("openai_messages projected subset", func(t *testing.T) {
		var buf bytes.Buffer
		if err := WriteRequestJSONLRow(&buf, row, JSONLFormatOpenAIMessages, []string{"request_id", "messages"}); err != nil {
			t.Fatalf("WriteRequestJSONLRow error: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &decoded); err != nil {
			t.Fatalf("invalid json: %v (%s)", err, buf.String())
		}
		if len(decoded) != 2 {
			t.Fatalf("expected 2 fields, got %v", decoded)
		}
		msgs, ok := decoded["messages"].([]any)
		if !ok || len(msgs) != 2 {
			t.Fatalf("expected 2 messages (user + assistant), got %v", decoded["messages"])
		}
	})
}
