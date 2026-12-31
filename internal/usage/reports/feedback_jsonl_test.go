package reports

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCreateFeedbackInputValidate(t *testing.T) {
	t.Parallel()

	val := 7.5
	weight := 0.8
	src := "evaluator"
	got, err := CreateFeedbackInput{
		Value:    &val,
		Weight:   &weight,
		Source:   &src,
		Metadata: json.RawMessage(`{"rubric":"accuracy","score_version":2}`),
	}.Validate()
	if err != nil {
		t.Fatalf("valid feedback rejected: %v", err)
	}
	if got.Value != 7.5 || got.Weight != 0.8 || got.Source != "evaluator" {
		t.Fatalf("unexpected validated feedback: %+v", got)
	}

	// Defaults when optional fields omitted.
	zero := 0.0
	def, err := CreateFeedbackInput{Value: &zero}.Validate()
	if err != nil {
		t.Fatalf("minimal feedback rejected: %v", err)
	}
	if def.Weight != 1.0 || def.Source != "api" || string(def.Metadata) != "{}" {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	tooLow := -10.1
	tooHigh := 10.1
	nan := math.NaN()
	negWeight := -0.1
	overWeight := 1.1
	badSource := "line1\nline2"
	longSource := strings.Repeat("a", 65)
	bigMeta := json.RawMessage(`{"k":"` + strings.Repeat("x", FeedbackMaxMetadataBytes) + `"}`)

	invalidCases := []struct {
		name   string
		input  CreateFeedbackInput
		status int
	}{
		{"missing value", CreateFeedbackInput{}, 400},
		{"NaN value", CreateFeedbackInput{Value: &nan}, 400},
		{"value below -10", CreateFeedbackInput{Value: &tooLow}, 422},
		{"value above 10", CreateFeedbackInput{Value: &tooHigh}, 422},
		{"negative weight", CreateFeedbackInput{Value: &zero, Weight: &negWeight}, 422},
		{"weight above 1", CreateFeedbackInput{Value: &zero, Weight: &overWeight}, 422},
		{"control char source", CreateFeedbackInput{Value: &zero, Source: &badSource}, 422},
		{"overlong source", CreateFeedbackInput{Value: &zero, Source: &longSource}, 422},
		{"array metadata", CreateFeedbackInput{Value: &zero, Metadata: json.RawMessage(`[1,2,3]`)}, 422},
		{"oversized metadata", CreateFeedbackInput{Value: &zero, Metadata: bigMeta}, 422},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.input.Validate()
			p := usageProblem(t, err)
			if p.Status != tc.status || p.Code != "invalid_feedback" {
				t.Fatalf("got %d %s, want %d invalid_feedback", p.Status, p.Code, tc.status)
			}
		})
	}
}

func TestRequestFiltersFeedbackPredicates(t *testing.T) {
	t.Parallel()

	yes := true
	no := false
	minScore := -5.0
	maxScore := 2.5
	tooHigh := 12.0

	if p := usageProblem(t, RequestFilters{FeedbackMin: &maxScore, FeedbackMax: &minScore}.Validate()); p.Status != 400 {
		t.Fatalf("inverted feedback range gave %d, want 400", p.Status)
	}
	if p := usageProblem(t, RequestFilters{HasFeedback: &no, FeedbackMin: &minScore}.Validate()); p.Status != 400 {
		t.Fatalf("has_feedback=false with feedback_min gave %d, want 400", p.Status)
	}
	if p := usageProblem(t, RequestFilters{FeedbackMax: &tooHigh}.Validate()); p.Status != 400 {
		t.Fatalf("feedback_max > 10 gave %d, want 400", p.Status)
	}

	filters := RequestFilters{
		HasFeedback: &yes,
		FeedbackMin: &minScore,
		FeedbackMax: &maxScore,
		Projects:    AllProjects(),
	}
	if err := filters.Validate(); err != nil {
		t.Fatalf("valid feedback filters rejected: %v", err)
	}
	var q filterQuery
	filters.push(&q)
	sql := q.sql()
	if !strings.Contains(sql, "EXISTS (SELECT 1 FROM olp.request_feedback") {
		t.Fatalf("expected EXISTS predicate in %q", sql)
	}
	if !strings.Contains(sql, ">= $1") || !strings.Contains(sql, "<= $2") {
		t.Fatalf("expected feedback score bounds in %q", sql)
	}
	if len(q.args) != 2 || q.args[0] != minScore || q.args[1] != maxScore {
		t.Fatalf("unexpected args: %v", q.args)
	}

	var qNo filterQuery
	RequestFilters{HasFeedback: &no, Projects: AllProjects()}.push(&qNo)
	if !strings.Contains(qNo.sql(), "NOT EXISTS (SELECT 1 FROM olp.request_feedback") {
		t.Fatalf("expected NOT EXISTS predicate in %q", qNo.sql())
	}
}

func TestParseJSONLFormat(t *testing.T) {
	t.Parallel()
	if got, err := ParseJSONLFormat(""); err != nil || got != JSONLFormatEvalRecord {
		t.Fatalf("default format = %q, %v; want eval_record", got, err)
	}
	if got, err := ParseJSONLFormat("openai_messages"); err != nil || got != JSONLFormatOpenAIMessages {
		t.Fatalf("openai_messages format = %q, %v", got, err)
	}
	_, err := ParseJSONLFormat("parquet")
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("invalid format gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
}

func TestRequestJSONLFormatsAndBounds(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	status := int32(200)
	inTok := int64(42)
	outTok := int64(18)
	model := "gpt-4o-mini"
	score := 1.0
	output := "Hello [REDACTED]!"

	rows := []RequestJSONLRow{
		{
			RequestExportRow: RequestExportRow{
				RequestListItem: RequestListItem{
					ID:            "req-with-payload",
					Route:         "support-chat",
					Operation:     "generation",
					Surface:       "openai-chat",
					StartedAt:     started,
					StatusCode:    &status,
					AttemptCount:  1,
					TokenTotals:   TokenTotals{InputTokens: &inTok, OutputTokens: &outTok},
					FeedbackCount: 1,
					FeedbackScore: &score,
				},
			},
			Model: &model,
			FeedbackEntries: []FeedbackEntry{
				{ID: "fb-1", RequestID: "req-with-payload", Value: 1, Weight: 1, Source: "console", Metadata: json.RawMessage(`{}`), CreatedAt: started},
			},
			PayloadAvailable: true,
			Input:            json.RawMessage(`{"system":"Be helpful","messages":[{"role":"user","content":"Hi [REDACTED]"}]}`),
			Output:           &output,
			ToolCalls:        json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]`),
		},
		{
			RequestExportRow: RequestExportRow{
				RequestListItem: RequestListItem{
					ID:            "req-no-payload",
					Route:         "support-chat",
					Operation:     "generation",
					Surface:       "openai-chat",
					StartedAt:     started,
					StatusCode:    &status,
					AttemptCount:  1,
					TokenTotals:   TokenTotals{InputTokens: &inTok, OutputTokens: &outTok},
					FeedbackCount: 0,
				},
			},
			Model:            &model,
			FeedbackEntries:  []FeedbackEntry{},
			PayloadAvailable: false,
		},
	}

	evalBytes, err := encodeJSONLRows(rows, JSONLFormatEvalRecord)
	if err != nil {
		t.Fatalf("RequestJSONL eval_record: %v", err)
	}
	evalLines := strings.Split(strings.TrimSpace(string(evalBytes)), "\n")
	if len(evalLines) != 2 {
		t.Fatalf("got %d eval lines, want 2", len(evalLines))
	}
	var firstEval, secondEval map[string]any
	if err := json.Unmarshal([]byte(evalLines[0]), &firstEval); err != nil {
		t.Fatalf("unmarshal eval line 0: %v", err)
	}
	if firstEval["payload_available"] != true || firstEval["output"] != output {
		t.Fatalf("unexpected first eval line: %+v", firstEval)
	}
	if err := json.Unmarshal([]byte(evalLines[1]), &secondEval); err != nil {
		t.Fatalf("unmarshal eval line 1: %v", err)
	}
	if secondEval["payload_available"] != false {
		t.Fatalf("expected payload_available=false on row without payload: %+v", secondEval)
	}
	if _, hasInput := secondEval["input"]; hasInput {
		t.Fatalf("expected input omitted when payload_available=false")
	}

	msgBytes, err := encodeJSONLRows(rows, JSONLFormatOpenAIMessages)
	if err != nil {
		t.Fatalf("RequestJSONL openai_messages: %v", err)
	}
	msgLines := strings.Split(strings.TrimSpace(string(msgBytes)), "\n")
	if len(msgLines) != 2 {
		t.Fatalf("got %d openai_messages lines, want 2", len(msgLines))
	}
	var firstMsg, secondMsg struct {
		PayloadAvailable bool            `json:"payload_available"`
		Messages         []openAIMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(msgLines[0]), &firstMsg); err != nil {
		t.Fatalf("unmarshal msg line 0: %v", err)
	}
	if !firstMsg.PayloadAvailable || len(firstMsg.Messages) != 3 {
		t.Fatalf("expected 3 messages (system, user, assistant), got %+v", firstMsg)
	}
	if firstMsg.Messages[0].Role != "system" || firstMsg.Messages[1].Role != "user" || firstMsg.Messages[2].Role != "assistant" || len(firstMsg.Messages[2].ToolCalls) != 1 {
		t.Fatalf("unexpected openai messages: %+v", firstMsg.Messages)
	}
	if err := json.Unmarshal([]byte(msgLines[1]), &secondMsg); err != nil {
		t.Fatalf("unmarshal msg line 1: %v", err)
	}
	if secondMsg.PayloadAvailable || len(secondMsg.Messages) != 0 {
		t.Fatalf("expected empty messages with payload_available=false, got %+v", secondMsg)
	}

	// Row limit: 10001 rows must return 422 export_too_large.
	_, err = encodeJSONLRows(make([]RequestJSONLRow, 10001), JSONLFormatEvalRecord)
	if p := usageProblem(t, err); p.Status != 422 || p.Code != "export_too_large" {
		t.Fatalf("oversized row count gave %d %s, want 422 export_too_large", p.Status, p.Code)
	}

	// Byte limit: >32 MiB must return 422 export_too_large.
	hugeOutput := strings.Repeat("a", 4<<20) // 4 MiB per row
	hugeRows := make([]RequestJSONLRow, 9)   // >36 MiB total
	for i := range hugeRows {
		hugeRows[i] = RequestJSONLRow{
			RequestExportRow: RequestExportRow{
				RequestListItem: RequestListItem{ID: "req-huge", StartedAt: started},
			},
			PayloadAvailable: true,
			Output:           &hugeOutput,
		}
	}
	_, err = encodeJSONLRows(hugeRows, JSONLFormatEvalRecord)
	if p := usageProblem(t, err); p.Status != 422 || p.Code != "export_too_large" {
		t.Fatalf("oversized byte export gave %d %s, want 422 export_too_large", p.Status, p.Code)
	}
}

func encodeJSONLRows(items []RequestJSONLRow, format JSONLFormat) ([]byte, error) {
	buffer := newJSONLBuffer()
	for _, item := range items {
		if err := buffer.appendRow(item, format); err != nil {
			return nil, err
		}
	}
	return buffer.Bytes(), nil
}

type fakeJSONLRows struct {
	pgx.Rows
	rows   [][]any
	index  int
	closed bool
}

func (r *fakeJSONLRows) Close()     { r.closed = true }
func (r *fakeJSONLRows) Err() error { return nil }
func (r *fakeJSONLRows) Next() bool {
	if r.index >= len(r.rows) {
		return false
	}
	r.index++
	return true
}

func (r *fakeJSONLRows) Scan(dest ...any) error {
	row := r.rows[r.index-1]
	if len(dest) != len(row) {
		return errors.New("scan column count mismatch")
	}
	for i, val := range row {
		if val == nil {
			continue
		}
		switch target := dest[i].(type) {
		case *string:
			*target = val.(string)
		case **string:
			s := val.(string)
			*target = &s
		case *time.Time:
			*target = val.(time.Time)
		case *int32:
			*target = val.(int32)
		case **int32:
			v := val.(int32)
			*target = &v
		case *int64:
			*target = val.(int64)
		case *bool:
			*target = val.(bool)
		case *[]byte:
			*target = val.([]byte)
		}
	}
	return nil
}

type fakeJSONLQueryer struct {
	lastSQL string
	rows    [][]any
}

func (q *fakeJSONLQueryer) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	q.lastSQL = sql
	return &fakeJSONLRows{rows: q.rows}, nil
}

func (q *fakeJSONLQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return nil
}

func makeFakeJSONLBaseRow(format JSONLFormat, id string, started time.Time) []any {
	var row RequestListItem
	// Match RequestListItem.scanTargets() + &item.Model; eval_record appends &feedbackRaw.
	n := len(row.scanTargets()) + 1
	vals := make([]any, n)
	vals[0] = id           // ID
	vals[5] = "chat-route" // Route
	vals[6] = "generation" // Operation
	vals[7] = "openai"     // Surface
	vals[8] = started      // StartedAt
	vals[10] = int32(200)  // StatusCode
	vals[14] = int32(1)    // AttemptCount
	vals[n-1] = "gpt-4o"   // Model
	if format == JSONLFormatEvalRecord {
		vals = append(vals, []byte("[]"))
	}
	return vals
}

func TestReadRequestJSONLExportGatingAndPayloadReads(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	projectID := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"

	t.Run("includePayloads=false omits payload join and emits metadata only", func(t *testing.T) {
		t.Parallel()
		for _, format := range []JSONLFormat{JSONLFormatEvalRecord, JSONLFormatOpenAIMessages} {
			q := &fakeJSONLQueryer{
				rows: [][]any{makeFakeJSONLBaseRow(format, "req-1", started)},
			}
			res, err := ReadRequestJSONLExport(t.Context(), q, RequestFilters{Projects: AllProjects()}, format, false)
			if err != nil {
				t.Fatalf("format=%s ReadRequestJSONLExport: %v", format, err)
			}
			if strings.Contains(q.lastSQL, "olp.request_captured_payloads") {
				t.Fatalf("format=%s unexpectedly joined request_captured_payloads when includePayloads=false: %s", format, q.lastSQL)
			}
			if len(res.PayloadReads) != 0 {
				t.Fatalf("format=%s PayloadReads = %+v, want empty", format, res.PayloadReads)
			}
			if !strings.Contains(string(res.Data), `"payload_available":false`) {
				t.Fatalf("format=%s output = %s, want payload_available:false", format, res.Data)
			}
		}
	})

	t.Run("includePayloads=true joins payloads and records only rows with available payloads", func(t *testing.T) {
		t.Parallel()
		for _, format := range []JSONLFormat{JSONLFormatEvalRecord, JSONLFormatOpenAIMessages} {
			rowWithPayload := append(makeFakeJSONLBaseRow(format, "req-with-payload", started),
				projectID,
				true,
				[]byte(`{"messages":[{"role":"user","content":"PAYLOAD_CANARY_12345"}]}`),
				"assistant canary reply",
				[]byte(`[]`),
			)
			rowWithoutPayload := append(makeFakeJSONLBaseRow(format, "req-without-payload", started),
				projectID,
				false,
				nil,
				nil,
				nil,
			)
			q := &fakeJSONLQueryer{
				rows: [][]any{rowWithPayload, rowWithoutPayload},
			}
			res, err := ReadRequestJSONLExport(t.Context(), q, RequestFilters{Projects: AllProjects()}, format, true)
			if err != nil {
				t.Fatalf("format=%s ReadRequestJSONLExport: %v", format, err)
			}
			if !strings.Contains(q.lastSQL, "LEFT JOIN olp.request_captured_payloads cp") {
				t.Fatalf("format=%s expected request_captured_payloads join: %s", format, q.lastSQL)
			}
			if !strings.Contains(string(res.Data), "PAYLOAD_CANARY_12345") {
				t.Fatalf("format=%s missing payload canary in output: %s", format, res.Data)
			}
			if len(res.PayloadReads) != 1 || res.PayloadReads[0].RequestID != "req-with-payload" || res.PayloadReads[0].ProjectID == nil || *res.PayloadReads[0].ProjectID != projectID {
				t.Fatalf("format=%s PayloadReads = %+v, want [req-with-payload/%s]", format, res.PayloadReads, projectID)
			}
		}
	})
}

func TestReadRequestJSONLExportQueryStructureByFormat(t *testing.T) {
	t.Parallel()

	t.Run("eval_record uses set-based CTEs, omits container_sessions, aggregates feedback once", func(t *testing.T) {
		rec := &recordingQueryer{}
		if _, err := ReadRequestJSONLExport(t.Context(), rec, RequestFilters{Projects: AllProjects()}, JSONLFormatEvalRecord, true); err != nil {
			t.Fatalf("ReadRequestJSONLExport eval_record: %v", err)
		}
		sql := rec.queries[0]
		for _, required := range []string{
			"WITH matched_requests AS MATERIALIZED",
			"usage_totals AS MATERIALIZED",
			"feedback_totals AS MATERIALIZED",
			"attempt_models AS MATERIALIZED",
			"SELECT DISTINCT ON (a.request_id, a.request_started_at)",
			"ORDER BY a.request_id, a.request_started_at, a.committed DESC, a.ordinal DESC",
			"jsonb_agg(jsonb_build_object(",
		} {
			if !strings.Contains(sql, required) {
				t.Errorf("eval_record SQL missing %q:\n%s", required, sql)
			}
		}
		for _, forbidden := range []string{"LEFT JOIN LATERAL", "container_sessions", "jsonb_array_elements"} {
			if strings.Contains(sql, forbidden) {
				t.Errorf("eval_record SQL unexpectedly contains %q:\n%s", forbidden, sql)
			}
		}
		if got := strings.Count(sql, "olp.request_feedback"); got != 1 {
			t.Errorf("eval_record SQL referenced olp.request_feedback %d times, want 1:\n%s", got, sql)
		}
	})

	t.Run("openai_messages skips feedback entry aggregation and container_sessions", func(t *testing.T) {
		rec := &recordingQueryer{}
		if _, err := ReadRequestJSONLExport(t.Context(), rec, RequestFilters{Projects: AllProjects()}, JSONLFormatOpenAIMessages, true); err != nil {
			t.Fatalf("ReadRequestJSONLExport openai_messages: %v", err)
		}
		sql := rec.queries[0]
		for _, required := range []string{
			"WITH matched_requests AS MATERIALIZED",
			"usage_totals AS MATERIALIZED",
			"feedback_totals AS MATERIALIZED",
			"attempt_models AS MATERIALIZED",
			"SELECT DISTINCT ON (a.request_id, a.request_started_at)",
		} {
			if !strings.Contains(sql, required) {
				t.Errorf("openai_messages SQL missing %q:\n%s", required, sql)
			}
		}
		for _, forbidden := range []string{"LEFT JOIN LATERAL", "container_sessions", "jsonb_agg(", "feedback_entries"} {
			if strings.Contains(sql, forbidden) {
				t.Errorf("openai_messages SQL unexpectedly contains %q:\n%s", forbidden, sql)
			}
		}
		if got := strings.Count(sql, "olp.request_feedback"); got != 1 {
			t.Errorf("openai_messages SQL referenced olp.request_feedback %d times, want 1:\n%s", got, sql)
		}
	})

	t.Run("feedback-filtered eval_record scans request_feedback once", func(t *testing.T) {
		rec := &recordingQueryer{}
		minScore := 0.5
		if _, err := ReadRequestJSONLExport(t.Context(), rec, RequestFilters{
			Projects:    AllProjects(),
			FeedbackMin: &minScore,
		}, JSONLFormatEvalRecord, true); err != nil {
			t.Fatalf("ReadRequestJSONLExport feedback-filtered: %v", err)
		}
		sql := rec.queries[0]
		if got := strings.Count(sql, "olp.request_feedback"); got != 1 {
			t.Errorf("feedback-filtered eval_record referenced olp.request_feedback %d times, want 1:\n%s", got, sql)
		}
		if !strings.Contains(sql, "WITH feedback_agg AS (") || !strings.Contains(sql, "jsonb_agg(jsonb_build_object(") {
			t.Errorf("expected single feedback_agg with jsonb_agg:\n%s", sql)
		}
	})
}
