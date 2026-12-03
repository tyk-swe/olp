package codeforward

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func codeReasoningEffort(t *testing.T, body []byte) (string, map[string]json.RawMessage) {
	t.Helper()
	var encoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &encoded); err != nil {
		t.Fatal(err)
	}
	var reasoning struct {
		Effort string `json:"effort"`
	}
	if value := encoded["reasoning"]; len(value) != 0 {
		if err := json.Unmarshal(value, &reasoning); err != nil {
			t.Fatal(err)
		}
	}
	return reasoning.Effort, encoded
}

func TestCodeTranslationReasoningControls(t *testing.T) {
	request := httptest.NewRequest("POST", "/code/route/messages", nil)
	body := []byte(`{"model":"route","max_tokens":4096,"output_config":{"effort":"xhigh"},"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"think"}]}`)
	payload, err := codeTranslateMessages(body, request, "route")
	if err != nil {
		t.Fatal(err)
	}
	effort, encoded := codeReasoningEffort(t, payload.body)
	if effort != "xhigh" || strings.Contains(string(payload.body), "budget_tokens") {
		t.Fatalf("reasoning translation = %s", payload.body)
	}
	if len(encoded["max_output_tokens"]) == 0 {
		t.Fatalf("pre-cloak payload lost output cap %s", payload.body)
	}

	budgetOnly := []byte(`{"model":"route","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"think"}]}`)
	payload, err = codeTranslateMessages(budgetOnly, request, "route")
	if err != nil {
		t.Fatal(err)
	}
	effort, encoded = codeReasoningEffort(t, payload.body)
	if effort != "" || len(encoded["reasoning"]) != 0 {
		t.Fatalf("numeric budget created Codex reasoning %s", payload.body)
	}
	if strings.Contains(string(payload.body), "budget_tokens") || len(encoded["max_output_tokens"]) == 0 {
		t.Fatalf("budget or pre-cloak output cap translation = %s", payload.body)
	}

	signed := []byte(`{"model":"route","max_tokens":4096,"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[{"type":"thinking","thinking":"private","signature":"opaque"},{"type":"text","text":"answer"}]}]}`)
	if payload, err := codeTranslateMessages(signed, request, "route"); err == nil {
		t.Fatalf("signed thinking history translated %s", payload.body)
	}

	chatEffort := []byte(`{"model":"route","reasoning_effort":"xhigh","messages":[{"role":"user","content":"think"}]}`)
	payload, err = codeTranslateChat(chatEffort, request, "route")
	if err != nil {
		t.Fatal(err)
	}
	effort, _ = codeReasoningEffort(t, payload.body)
	if effort != "xhigh" {
		t.Fatalf("chat reasoning translation = %s", payload.body)
	}
	if payload, err := codeTranslateChat([]byte(`{"model":"route","reasoning_effort":"extreme","messages":[{"role":"user","content":"think"}]}`), request, "route"); err == nil {
		t.Fatalf("invalid chat reasoning effort translated %s", payload.body)
	}

	chat := []byte(`{"model":"route","messages":[{"role":"user","content":"start"},{"role":"assistant","content":"answer","reasoning_content":"private"}]}`)
	if payload, err := codeTranslateChat(chat, request, "route"); err == nil {
		t.Fatalf("signed chat reasoning history translated %s", payload.body)
	}
}
