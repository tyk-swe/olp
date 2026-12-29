package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestParseBulkItemsJSONLNativeAndRoundTrip(t *testing.T) {
	t.Parallel()
	original := []DatasetItem{
		{
			ID:             ids.New(),
			DatasetID:      ids.New(),
			Input:          "Summarize the invoice",
			Variables:      map[string]json.RawMessage{"lang": json.RawMessage(`"en"`), "max_words": json.RawMessage(`50`)},
			ExpectedOutput: "Total due is $42.00.",
			Metadata:       map[string]any{"source": "request_log", "request_id": "req-1", "trace_id": "abcd", "route": "billing"},
		},
		{
			ID:             ids.New(),
			DatasetID:      ids.New(),
			Input:          "Translate greeting",
			Variables:      map[string]json.RawMessage{},
			ExpectedOutput: "Hola",
			Metadata:       map[string]any{},
		},
	}

	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	for _, item := range original {
		if err := encoder.Encode(DatasetItemWrite{Input: item.Input, Variables: item.Variables, ExpectedOutput: item.ExpectedOutput, Metadata: item.Metadata}); err != nil {
			t.Fatal(err)
		}
	}
	parsed, err := ParseBulkItems(ImportFormatJSONL, encoded.Bytes())
	if err != nil {
		t.Fatalf("ParseBulkItems round-trip failed: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("expected 2 items, got %d", len(parsed))
	}
	if parsed[0].Input != original[0].Input || parsed[0].ExpectedOutput != original[0].ExpectedOutput {
		t.Fatalf("item 0 mismatch: %+v", parsed[0])
	}
	if string(parsed[0].Variables["lang"]) != `"en"` || string(parsed[0].Variables["max_words"]) != `50` {
		t.Fatalf("item 0 variables mismatch: %+v", parsed[0].Variables)
	}
	if parsed[0].Metadata["request_id"] != "req-1" || parsed[0].Metadata["trace_id"] != "abcd" || parsed[0].Metadata["route"] != "billing" {
		t.Fatalf("item 0 metadata mismatch: %+v", parsed[0].Metadata)
	}
}

func TestParseBulkItemsJSONLEvalRecordAndOpenAIMessages(t *testing.T) {
	t.Parallel()
	jsonl := strings.Join([]string{
		`{"request_id":"req-1","trace_id":"0123456789abcdef0123456789abcdef","route":"support","payload_available":true,"input":{"messages":[{"role":"system","content":"Be brief"},{"role":"user","content":"Where is my order?"}]},"output":"Your order arrives tomorrow."}`,
		`{"request_id":"req-2","trace_id":"fedcba9876543210fedcba9876543210","route":"chat","payload_available":true,"messages":[{"role":"user","content":[{"type":"text","text":"Hi there"}]},{"role":"assistant","content":"Hello!"}]}`,
	}, "\n")

	items, err := ParseBulkItems("", []byte(jsonl))
	if err != nil {
		t.Fatalf("ParseBulkItems failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].Input != "Where is my order?" || items[0].ExpectedOutput != "Your order arrives tomorrow." {
		t.Fatalf("eval_record mismatch: %+v", items[0])
	}
	if items[0].Metadata["source"] != "eval_record" || items[0].Metadata["request_id"] != "req-1" || items[0].Metadata["route"] != "support" {
		t.Fatalf("eval_record provenance mismatch: %+v", items[0].Metadata)
	}
	if items[1].Input != "Hi there" || items[1].ExpectedOutput != "Hello!" {
		t.Fatalf("openai_messages mismatch: %+v", items[1])
	}
	if items[1].Metadata["source"] != "openai_messages" || items[1].Metadata["request_id"] != "req-2" {
		t.Fatalf("openai_messages provenance mismatch: %+v", items[1].Metadata)
	}
}

func TestParseBulkItemsCSV(t *testing.T) {
	t.Parallel()
	csvPayload := "\xEF\xBB\xBFinput,expected_output,variables,metadata\r\n" +
		`"What is 2+2?","4","{""mode"":""math""}","{""tag"":""smoke""}"` + "\r\n" +
		`"Capital of France","Paris","",""` + "\r\n"

	items, err := ParseBulkItems(ImportFormatCSV, []byte(csvPayload))
	if err != nil {
		t.Fatalf("ParseBulkItems CSV failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].Input != "What is 2+2?" || items[0].ExpectedOutput != "4" {
		t.Fatalf("row 0 mismatch: %+v", items[0])
	}
	if string(items[0].Variables["mode"]) != `"math"` {
		t.Fatalf("row 0 variables mismatch: %+v", items[0].Variables)
	}
	if items[0].Metadata["tag"] != "smoke" {
		t.Fatalf("row 0 metadata mismatch: %+v", items[0].Metadata)
	}
}

func TestParseBulkItemsLineNumberedErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		format    string
		payload   string
		wantMatch string
	}{
		{
			name:      "invalid json on line 2",
			format:    ImportFormatJSONL,
			payload:   "{\"input\":\"ok\"}\n{bad json}\n",
			wantMatch: "line 2:",
		},
		{
			name:      "eval_record without payload on line 2",
			format:    ImportFormatJSONL,
			payload:   "{\"input\":\"ok\"}\n{\"request_id\":\"r1\",\"payload_available\":false}\n",
			wantMatch: "line 2:",
		},
		{
			name: "broken first CSV column", format: ImportFormatCSV, payload: "input\n\"unterminated", wantMatch: "line 2:"}, {name: "duplicate CSV header", format: ImportFormatCSV, payload: "input,input\na,b", wantMatch: "line 1:"}, {name: "oversized input on line 3",
			format:    ImportFormatJSONL,
			payload:   "{\"input\":\"a\"}\n\n{\"input\":\"" + strings.Repeat("x", 65537) + "\"}\n",
			wantMatch: "line 3:",
		},
		{
			name:      "csv invalid variables json on line 3",
			format:    ImportFormatCSV,
			payload:   "input,expected_output,variables\nok,yes,{}\nbad,no,not-json\n",
			wantMatch: "line 3:",
		},
		{
			name:      "csv missing known columns",
			format:    ImportFormatCSV,
			payload:   "foo,bar\n1,2\n",
			wantMatch: "line 1:",
		},
		{
			name:      "exceeds hard max items",
			format:    ImportFormatJSONL,
			payload:   strings.Repeat("{\"input\":\"hi\"}\n", HardMaxItems+1),
			wantMatch: "exceeds maximum of 500",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseBulkItems(tc.format, []byte(tc.payload))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantMatch)
			}
			prob, ok := errors.AsType[*problem.Problem](err)
			if !ok || prob.Status != http.StatusUnprocessableEntity {
				t.Fatalf("expected 422 problem error, got %T %v", err, err)
			}
			if !strings.Contains(prob.Detail, tc.wantMatch) {
				t.Fatalf("expected detail containing %q, got %q", tc.wantMatch, prob.Detail)
			}
		})
	}
}

func TestImportLogFiltersToRequestFiltersAuthzAndValidation(t *testing.T) {
	t.Parallel()
	allowedProject := ids.New()
	otherProject := ids.New()
	principal := authz.Principal{
		User:        authz.User{ID: ids.New(), Role: "operator"},
		AllProjects: false,
		Projects:    map[string]string{allowedProject: "viewer"},
	}

	route := "support-chat"
	statusClass := "errors"
	traceID := "0123456789abcdef0123456789abcdef"
	rf, err := (ImportLogFilters{
		ProjectID:   &allowedProject,
		Route:       &route,
		StatusClass: &statusClass,
		TraceID:     &traceID,
		Attribution: []string{"env=prod"},
	}).ToRequestFilters(principal)
	if err != nil {
		t.Fatalf("expected valid filters, got %v", err)
	}
	if rf.Route == nil || *rf.Route != "support-chat" || len(rf.TraceID) != 16 || len(rf.Attributions) != 1 {
		t.Fatalf("unexpected converted filters: %+v", rf)
	}

	// Unauthorized project filter must be rejected.
	if _, err := (ImportLogFilters{ProjectID: &otherProject}).ToRequestFilters(principal); err == nil {
		t.Fatalf("expected unauthorized project_id to be rejected")
	}

	// Invalid trace_id must be rejected.
	badTrace := "not-hex"
	if _, err := (ImportLogFilters{TraceID: &badTrace}).ToRequestFilters(principal); err == nil {
		t.Fatalf("expected invalid trace_id to be rejected")
	}
}

func TestImportItemsFromLogsRequiresReadPayloads(t *testing.T) {
	t.Parallel()
	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets/"+ids.New()+"/items/from-logs", strings.NewReader(`{}`))
	// Viewer lacks ReadPayloads
	principal := authz.Principal{
		User:        authz.User{ID: ids.New(), Role: "viewer"},
		AllProjects: true,
	}
	_, err := s.importItemsFromLogs(req, principal)
	if err == nil {
		t.Fatalf("expected error when caller lacks ReadPayloads")
	}
	prob, ok := errors.AsType[*problem.Problem](err)
	if !ok || prob.Status != http.StatusForbidden {
		t.Fatalf("expected 403 forbidden, got %v", err)
	}
}
