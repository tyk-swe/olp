package wire_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/wire"
)

func TestPortableInitialRequestDistinguishesPortableAndStatefulBodies(t *testing.T) {
	responsesReq := code.Request{Operation: code.Operation{Name: "responses", Model: "gpt-5.4", Identity: code.Identity{Conversation: "t1"}}}
	portableResponses := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"hi"}],"stream":true,"reasoning":{"effort":"medium"},"tools":[{"type":"function","name":"read","parameters":{"type":"object"}}]}`)
	if !wire.PortableInitialRequest(portableResponses, http.Header{}, responsesReq) {
		t.Fatal("expected simple initial responses request to be portable")
	}
	if wire.PortableInitialRequest(portableResponses, http.Header{"X-Codex-Turn-State": {"turn-1"}}, responsesReq) {
		t.Fatal("request with X-Codex-Turn-State must not be portable")
	}
	withPrevious := responsesReq
	withPrevious.PreviousResponse = "resp_1"
	if wire.PortableInitialRequest(portableResponses, http.Header{}, withPrevious) {
		t.Fatal("request with previous_response_id must not be portable")
	}
	if wire.PortableInitialRequest([]byte(`{"model":"gpt-5.4","input":[{"role":"assistant","content":"prior"}]}`), http.Header{}, responsesReq) {
		t.Fatal("request with assistant history must not be portable")
	}

	messagesReq := code.Request{Operation: code.Operation{Name: "messages", Model: "claude-sonnet-4-6"}}
	portableMessages := []byte(`{"model":"claude-sonnet-4-6","system":"helpful","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"max_tokens":256,"tools":[{"name":"bash","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto"}}`)
	if !wire.PortableInitialRequest(portableMessages, http.Header{}, messagesReq) {
		t.Fatal("expected initial messages request to be portable")
	}
	if wire.PortableInitialRequest([]byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}],"thinking":true}`), http.Header{}, messagesReq) {
		t.Fatal("messages request with non-object thinking field must not be portable")
	}

	chatReq := code.Request{Operation: code.Operation{Name: "chat", Model: "gpt-5.4"}}
	portableChat := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","stream_options":{"include_usage":true}}`)
	if !wire.PortableInitialRequest(portableChat, http.Header{}, chatReq) {
		t.Fatal("expected initial chat request to be portable")
	}
	if wire.PortableInitialRequest([]byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"xhigh"}`), http.Header{}, chatReq) {
		t.Fatal("unsupported reasoning_effort must not be portable")
	}
}

func TestPortableInitialCLIRequests(t *testing.T) {
	responses := code.Request{Operation: code.Operation{Name: "responses"}}
	codex := []byte(`{
		"model":"model","stream":true,"store":false,"parallel_tool_calls":true,"tool_choice":"auto",
		"client_metadata":{"turn_id":"turn"},"prompt_cache_key":"session","include":["reasoning.encrypted_content"],
		"stream_options":{"reasoning_summary_delivery":"sequential_cutoff","include_obfuscation":true,"include_usage":true},
		"reasoning":{"effort":"high"},"input":[
			{"type":"message","role":"developer","id":"msg_1","content":[{"type":"input_text","text":"Review changes"}],
			 "internal_chat_message_metadata_passthrough":{"turn_id":"turn","create_time":123,"content_item_kinds":["text"]}},
			{"type":"message","role":"user","id":"msg_2","content":[{"type":"input_text","text":"Check the diff"}]}
		],"tools":[
			{"type":"function","name":"exec_command","parameters":{"type":"object"}},
			{"type":"custom","name":"apply_patch","description":"Edit files","format":{"type":"grammar","syntax":"lark","definition":"start: WORD"}},
			{"type":"namespace","name":"multi_agent_v1","description":"Agents","tools":[
				{"type":"function","name":"close_agent","parameters":{"type":"object"}},{"type":"custom","name":"send_input"}]},
			{"type":"web_search","external_web_access":false}
		]
	}`)
	if !wire.PortableInitialRequest(codex, nil, responses) {
		t.Fatal("Codex CLI 0.178.0 initial request rejected")
	}

	messages := code.Request{Operation: code.Operation{Name: "messages"}}
	for _, thinking := range []string{`{"type":"adaptive","display":"omitted"}`, `{"type":"adaptive"}`, `{"type":"enabled","budget_tokens":1024}`} {
		claude := []byte(`{
			"model":"model","stream":true,"max_tokens":32000,"metadata":{"user_id":"session"},
			"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},
			"thinking":` + thinking + `,"output_config":{"effort":"high"},
			"system":[{"type":"text","text":"Review changes","cache_control":{"type":"ephemeral"}}],
			"messages":[{"role":"user","content":[{"type":"text","text":"Check the diff","cache_control":{"type":"ephemeral"}}]}],
			"tools":[{"type":"custom","name":"Read","input_schema":{"type":"object"},"eager_input_streaming":true,"cache_control":{"type":"ephemeral"}}]
		}`)
		if !wire.PortableInitialRequest(claude, nil, messages) {
			t.Errorf("Claude Code 2.1.346 initial request rejected with thinking %s", thinking)
		}
	}
}

func TestPortableInitialRequestRejectsStateAndMalformedOptions(t *testing.T) {
	responses := code.Request{Operation: code.Operation{Name: "responses"}}
	for _, fields := range []string{
		`"previous_response_id":"resp_1"`, `"conversation":"conv_1"`, `"compaction_trigger":true`,
		`"prompt":{"id":"p"}`, `"container":"c"`, `"client_metadata":"turn"`,
		`"stream_options":{"reasoning_summary_delivery":true}`, `"stream_options":{"include_usage":"yes"}`,
		`"tools":[{"type":"namespace","name":"ns","tools":[{"type":"local_shell"}]}]`,
		`"tools":[{"type":"web_search","file_id":"file"}]`, `"tools":[{"type":"custom","name":"patch","format":"grammar"}]`,
		`"tools":[{"type":"file_search"}]`, `"tools":[{"type":"code_interpreter"}]`,
		`"tools":[{"type":"local_shell"}]`, `"tools":[{"type":"computer_use"}]`,
	} {
		if wire.PortableInitialRequest([]byte(`{"input":"hello",`+fields+`}`), nil, responses) {
			t.Errorf("accepted %s", fields)
		}
	}
	for _, item := range []string{
		`{"type":"item_reference","id":"msg_1"}`, `{"type":"function_call_output","call_id":"call","output":"done"}`,
		`{"role":"user","content":[{"type":"input_file","file_id":"file"}]}`,
		`{"role":"user","content":"hi","id":42}`, `{"role":"user","content":"hi","internal_chat_message_metadata_passthrough":true}`,
	} {
		if wire.PortableInitialRequest([]byte(`{"input":[`+item+`]}`), nil, responses) {
			t.Errorf("accepted %s", item)
		}
	}
	messages := code.Request{Operation: code.Operation{Name: "messages"}}
	for _, kind := range []string{"web_search_20250305", "web_fetch_20250910", "code_execution_20250522"} {
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"` + kind + `","name":"tool","input_schema":{"type":"object"}}]}`)
		if wire.PortableInitialRequest(body, nil, messages) {
			t.Errorf("accepted server tool %s", kind)
		}
	}
	for _, message := range []string{`{"role":"assistant","content":"prior"}`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"id","content":"done"}]}`} {
		if wire.PortableInitialRequest([]byte(`{"messages":[`+message+`]}`), nil, messages) {
			t.Errorf("accepted %s", message)
		}
	}
}
