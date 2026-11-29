package codewire_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
)

func TestPortableInitialRequestDistinguishesPortableAndStatefulBodies(t *testing.T) {
	responsesReq := codemode.Request{Operation: codemode.Operation{Name: "responses", Model: "gpt-5.4", Identity: codemode.Identity{Conversation: "t1"}}}
	portableResponses := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"hi"}],"stream":true,"reasoning":{"effort":"medium"},"tools":[{"type":"function","name":"read","parameters":{"type":"object"}}]}`)
	if !codewire.PortableInitialRequest(portableResponses, http.Header{}, responsesReq) {
		t.Fatal("expected simple initial responses request to be portable")
	}
	if codewire.PortableInitialRequest(portableResponses, http.Header{"X-Codex-Turn-State": {"turn-1"}}, responsesReq) {
		t.Fatal("request with X-Codex-Turn-State must not be portable")
	}
	withPrevious := responsesReq
	withPrevious.PreviousResponse = "resp_1"
	if codewire.PortableInitialRequest(portableResponses, http.Header{}, withPrevious) {
		t.Fatal("request with previous_response_id must not be portable")
	}
	if codewire.PortableInitialRequest([]byte(`{"model":"gpt-5.4","input":[{"role":"assistant","content":"prior"}]}`), http.Header{}, responsesReq) {
		t.Fatal("request with assistant history must not be portable")
	}

	messagesReq := codemode.Request{Operation: codemode.Operation{Name: "messages", Model: "claude-sonnet-4-6"}}
	portableMessages := []byte(`{"model":"claude-sonnet-4-6","system":"helpful","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"max_tokens":256,"tools":[{"name":"bash","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto"}}`)
	if !codewire.PortableInitialRequest(portableMessages, http.Header{}, messagesReq) {
		t.Fatal("expected initial messages request to be portable")
	}
	if codewire.PortableInitialRequest([]byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled"}}`), http.Header{}, messagesReq) {
		t.Fatal("messages request with unknown/thinking field must not be portable")
	}

	chatReq := codemode.Request{Operation: codemode.Operation{Name: "chat", Model: "gpt-5.4"}}
	portableChat := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","stream_options":{"include_usage":true}}`)
	if !codewire.PortableInitialRequest(portableChat, http.Header{}, chatReq) {
		t.Fatal("expected initial chat request to be portable")
	}
	if codewire.PortableInitialRequest([]byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"xhigh"}`), http.Header{}, chatReq) {
		t.Fatal("unsupported reasoning_effort must not be portable")
	}
}
