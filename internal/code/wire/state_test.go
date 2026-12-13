package wire_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestValidateGenericRequestRefusesStatefulControls(t *testing.T) {
	generic := code.Request{Operation: code.Operation{Name: "responses", Model: "gpt-5.4", Identity: code.Identity{Conversation: "olp:request/123"}}}
	stateless, err := oif.ParseJSON([]byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateGenericRequest(stateless.Root(), http.Header{}, generic); err != nil {
		t.Fatalf("stateless generic request refused: %v", err)
	}

	if err := wire.ValidateGenericRequest(stateless.Root(), http.Header{"X-Codex-Turn-State": {"turn-1"}}, generic); !isRefusal(err, 409, "code_parent_unresolved") {
		t.Fatalf("turn-state err = %v, want 409", err)
	}

	for name, body := range map[string]string{
		"container field":       `{"model":"gpt-5.4","container":"c1","input":"hi"}`,
		"prompt reference":      `{"model":"gpt-5.4","prompt":{"id":"p1"},"input":"hi"}`,
		"file_id attachment":    `{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]}`,
		"file_search tool":      `{"model":"gpt-5.4","input":"hi","tools":[{"type":"file_search","vector_store_ids":["vs_1"]}]}`,
		"code_interpreter tool": `{"model":"gpt-5.4","input":"hi","tools":[{"type":"code_interpreter"}]}`,
	} {
		doc, parseErr := oif.ParseJSON([]byte(body), oif.Limits{})
		if parseErr != nil {
			t.Fatalf("%s parse err: %v", name, parseErr)
		}
		if err := wire.ValidateGenericRequest(doc.Root(), http.Header{}, generic); !isRefusal(err, 409, "code_parent_unresolved") {
			t.Fatalf("%s err = %v, want 409 code_parent_unresolved", name, err)
		}
	}

	for name, tc := range map[string]struct {
		op   string
		body string
	}{
		"stateless web_search and custom tool": {"responses", `{"model":"gpt-5.4","input":[{"type":"reasoning","summary":[]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"tools":[{"type":"web_search"},{"type":"custom","name":"patch"}]}`},
		"chat image_url and inline file":       {"chat", `{"model":"gpt-5.4","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}},{"type":"file","file":{"file_data":"data:text/plain;base64,aGk="}}]}]}`},
		"anthropic thinking and text doc":      {"messages", `{"model":"claude-sonnet-4-6","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"..."}]},{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hi"}}]}],"tools":[{"type":"custom","name":"read","input_schema":{"type":"object"}}]}`},
	} {
		doc, parseErr := oif.ParseJSON([]byte(tc.body), oif.Limits{})
		if parseErr != nil {
			t.Fatalf("%s parse err: %v", name, parseErr)
		}
		req := code.Request{Operation: code.Operation{Name: tc.op, Model: "gpt-5.4", Identity: code.Identity{Conversation: "olp:request/123"}}}
		if err := wire.ValidateGenericRequest(doc.Root(), http.Header{}, req); err != nil {
			t.Fatalf("%s unexpectedly refused: %v", name, err)
		}
	}

	named := code.Request{Operation: code.Operation{Name: "responses", Model: "gpt-5.4", Identity: code.Identity{Conversation: "thread-1"}}}
	doc, _ := oif.ParseJSON([]byte(`{"model":"gpt-5.4","container":"c1","input":"hi"}`), oif.Limits{})
	if err := wire.ValidateGenericRequest(doc.Root(), http.Header{"X-Codex-Turn-State": {"turn-1"}}, named); err != nil {
		t.Fatalf("non-generic identity should bypass generic guard, got %v", err)
	}
}
