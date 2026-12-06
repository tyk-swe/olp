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
		"container field":    `{"model":"gpt-5.4","container":"c1","input":"hi"}`,
		"prompt reference":   `{"model":"gpt-5.4","prompt":{"id":"p1"},"input":"hi"}`,
		"file_id attachment": `{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]}`,
		"server tool":        `{"model":"gpt-5.4","input":"hi","tools":[{"type":"web_search"}]}`,
	} {
		doc, parseErr := oif.ParseJSON([]byte(body), oif.Limits{})
		if parseErr != nil {
			t.Fatalf("%s parse err: %v", name, parseErr)
		}
		if err := wire.ValidateGenericRequest(doc.Root(), http.Header{}, generic); !isRefusal(err, 409, "code_parent_unresolved") {
			t.Fatalf("%s err = %v, want 409 code_parent_unresolved", name, err)
		}
	}

	named := code.Request{Operation: code.Operation{Name: "responses", Model: "gpt-5.4", Identity: code.Identity{Conversation: "thread-1"}}}
	doc, _ := oif.ParseJSON([]byte(`{"model":"gpt-5.4","container":"c1","input":"hi"}`), oif.Limits{})
	if err := wire.ValidateGenericRequest(doc.Root(), http.Header{"X-Codex-Turn-State": {"turn-1"}}, named); err != nil {
		t.Fatalf("non-generic identity should bypass generic guard, got %v", err)
	}
}
