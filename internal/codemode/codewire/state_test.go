package codewire_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestValidateGenericRequestRefusesStatefulControls(t *testing.T) {
	generic := codemode.Request{Operation: codemode.Operation{Name: "responses", Model: "gpt-5.4", Identity: codemode.Identity{Conversation: "olp:request/123"}}}
	stateless, err := oif.ParseJSON([]byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := codewire.ValidateGenericRequest(stateless.Root(), http.Header{}, generic); err != nil {
		t.Fatalf("stateless generic request refused: %v", err)
	}

	if err := codewire.ValidateGenericRequest(stateless.Root(), http.Header{"X-Codex-Turn-State": {"turn-1"}}, generic); !isRefusal(err, 409, "code_parent_unresolved") {
		t.Fatalf("turn-state err = %v, want 409", err)
	}

	for name, body := range map[string]string{
		"container field":    `{"model":"gpt-5.4","container":"c1","input":"hi"}`,
		"prompt reference":   `{"model":"gpt-5.4","prompt":{"id":"p1"},"input":"hi"}`,
		"file_id attachment": `{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]}`,
		"server tool":        `{"model":"gpt-5.4","input":"hi","tools":[{"type":"web_search"}]}`,
	} {
		doc, parseErr := oif.ParseJSON([]byte(body), oif.Limits{})
		if parseErr != nil {
			t.Fatalf("%s parse err: %v", name, parseErr)
		}
		if err := codewire.ValidateGenericRequest(doc.Root(), http.Header{}, generic); !isRefusal(err, 409, "code_parent_unresolved") {
			t.Fatalf("%s err = %v, want 409 code_parent_unresolved", name, err)
		}
	}

	named := codemode.Request{Operation: codemode.Operation{Name: "responses", Model: "gpt-5.4", Identity: codemode.Identity{Conversation: "thread-1"}}}
	doc, _ := oif.ParseJSON([]byte(`{"model":"gpt-5.4","container":"c1","input":"hi"}`), oif.Limits{})
	if err := codewire.ValidateGenericRequest(doc.Root(), http.Header{"X-Codex-Turn-State": {"turn-1"}}, named); err != nil {
		t.Fatalf("non-generic identity should bypass generic guard, got %v", err)
	}
}
