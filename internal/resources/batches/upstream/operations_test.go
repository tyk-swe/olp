package upstream

import (
	"bytes"
	"strings"
	"testing"
)

func TestExtractAndFilterFailedLines(t *testing.T) {
	errorStream := strings.Join([]string{
		`{"id":"err_1","custom_id":"req-2","error":{"code":"rate_limit_exceeded","message":"retry later"}}`,
		`{"id":"err_2","custom_id":"req-4","error":{"code":"server_error","message":"upstream timeout"}}`,
	}, "\n") + "\n"

	failed, err := ExtractFailedCustomIDs(strings.NewReader(errorStream), 0)
	if err != nil {
		t.Fatalf("ExtractFailedCustomIDs error: %v", err)
	}
	if len(failed) != 2 {
		t.Fatalf("got %d failed IDs, want 2", len(failed))
	}

	inputStream := strings.Join([]string{
		`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"first"}]}}`,
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"second"}]}}`,
		`{"custom_id":"req-3","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"third"}]}}`,
		`{"custom_id":"req-4","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"fourth"}]}}`,
	}, "\n") + "\n"

	var filtered bytes.Buffer
	matched, err := FilterInputLinesByCustomID(strings.NewReader(inputStream), &filtered, failed, 0)
	if err != nil {
		t.Fatalf("FilterInputLinesByCustomID error: %v", err)
	}
	if matched != 2 {
		t.Fatalf("matched = %d, want 2", matched)
	}
	out := filtered.String()
	if strings.Contains(out, "req-1") || strings.Contains(out, "req-3") {
		t.Fatalf("filtered output unexpectedly kept succeeded lines: %s", out)
	}
	if !strings.Contains(out, "req-2") || !strings.Contains(out, "req-4") {
		t.Fatalf("filtered output missing failed lines: %s", out)
	}
}
