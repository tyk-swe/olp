package wire_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/wire"
)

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
