package code

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/secrets"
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
	attempt := &codeAttempt{attemptSpec: attemptSpec{model: "route", endpoint: adapter.Endpoint{Protocol: code.ProtocolResponses}}}
	request := httptest.NewRequest("POST", "/code/route/messages", nil)
	body := []byte(`{"model":"route","max_tokens":4096,"output_config":{"effort":"xhigh"},"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"think"}]}`)
	payload, err := codeTranslate(attempt, request, wire.Anthropic, body)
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
	payload, err = codeTranslate(attempt, request, wire.Anthropic, budgetOnly)
	if err != nil {
		t.Fatal(err)
	}
	effort, encoded = codeReasoningEffort(t, payload.body)
	if effort != "low" {
		t.Fatalf("numeric budget mapped to unexpected effort %s", payload.body)
	}
	if strings.Contains(string(payload.body), "budget_tokens") || len(encoded["max_output_tokens"]) == 0 {
		t.Fatalf("budget or pre-cloak output cap translation = %s", payload.body)
	}

	signed := []byte(`{"model":"route","max_tokens":4096,"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[{"type":"thinking","thinking":"private","signature":"opaque"},{"type":"text","text":"answer"}]}]}`)
	if payload, err := codeTranslate(attempt, request, wire.Anthropic, signed); err != nil || strings.Contains(string(payload.body), "opaque") {
		t.Fatalf("thinking history translation = %s, error %v", payload.body, err)
	}

	chatEffort := []byte(`{"model":"route","reasoning_effort":"xhigh","messages":[{"role":"user","content":"think"}]}`)
	payload, err = codeTranslate(attempt, request, wire.Chat, chatEffort)
	if err != nil {
		t.Fatal(err)
	}
	effort, _ = codeReasoningEffort(t, payload.body)
	if effort != "xhigh" {
		t.Fatalf("chat reasoning translation = %s", payload.body)
	}
	if payload, err := codeTranslate(attempt, request, wire.Chat, []byte(`{"model":"route","reasoning_effort":"extreme","messages":[{"role":"user","content":"think"}]}`)); err == nil {
		t.Fatalf("invalid chat reasoning effort translated %s", payload.body)
	}

	chat := []byte(`{"model":"route","messages":[{"role":"user","content":"start"},{"role":"assistant","content":"answer","reasoning_content":"private"}]}`)
	if payload, err := codeTranslate(attempt, request, wire.Chat, chat); err != nil || strings.Contains(string(payload.body), "private") {
		t.Fatalf("chat reasoning history translation = %s, error %v", payload.body, err)
	}
}

const inlinePNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jQncAAAAASUVORK5CYII="

func TestCodeTranslationRequests(t *testing.T) {
	const schema = `{"type":"object","properties":{}}`
	clients := []struct {
		protocol code.Protocol
		body     string
	}{
		{code.ProtocolMessages, `{"model":"public","stream":true,"max_tokens":1024,"system":[{"type":"text","text":"Review changes","cache_control":{"type":"ephemeral"}}],"metadata":{"user_id":"session"},"output_config":{"effort":"max"},"tools":[{"type":"custom","name":"read_file","input_schema":` + schema + `}],"messages":[{"role":"user","content":[{"type":"text","text":"Read this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + inlinePNG + `"}}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"read_file","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"file contents"}]}]}`},
		{code.ProtocolChat, `{"model":"public","stream":true,"stream_options":{"include_usage":false},"messages":[{"role":"system","content":"Review changes"},{"role":"user","content":[{"type":"text","text":"Read this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + inlinePNG + `"}}]},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"file contents"}],"reasoning_effort":"minimal","tools":[{"type":"function","function":{"name":"read_file","parameters":` + schema + `}}]}`},
		{code.ProtocolResponses, `{"model":"public","stream":true,"instructions":"Review changes","service_tier":"fast","store":false,"include":["reasoning.encrypted_content"],"prompt_cache_key":"session","client_metadata":{"turn_id":"turn"},"text":{"verbosity":"low"},"parallel_tool_calls":false,"reasoning":{"effort":"max"},"tools":[{"type":"function","name":"read_file","parameters":` + schema + `}],"input":[{"role":"user","content":[{"type":"input_text","text":"Read this"},{"type":"input_image","image_url":"data:image/png;base64,` + inlinePNG + `"}]},{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"file contents"}]}`},
	}
	upstreams := []struct {
		endpoint            adapter.Endpoint
		image, tool, effort string
	}{
		{adapter.Endpoint{Protocol: code.ProtocolResponses}, "/input/1/content/1/image_url", "/tools/0/name", "/reasoning/effort"},
		{adapter.Endpoint{Protocol: code.ProtocolMessages}, "/messages/0/content/1/source/data", "/tools/0/name", "/output_config/effort"},
		{adapter.Endpoint{Protocol: code.ProtocolChat}, "/messages/1/content/1/image_url/url", "/tools/0/function/name", "/reasoning_effort"},
		{adapter.Endpoint{Target: adapter.TargetAntigravity, Protocol: code.ProtocolChat}, "/request/contents/0/parts/1/inlineData/data", "/request/tools/0/functionDeclarations/0/name", "/request/generationConfig/thinkingConfig/thinkingLevel"},
	}
	for _, client := range clients {
		for _, upstream := range upstreams {
			target := upstreamFormat(upstream.endpoint)
			if codeFamily(client.protocol) == target {
				continue
			}
			t.Run(string(client.protocol)+" to "+string(target), func(t *testing.T) {
				attempt := &codeAttempt{attemptSpec: attemptSpec{model: "backend", publicModel: "public", endpoint: upstream.endpoint, auth: code.Authorization{ProjectID: "project"}}}
				expected := map[code.Protocol]struct{ models, limit string }{
					code.ProtocolMessages:  {`{"backend":{"max_output_tokens":8192,"context_length":32768}}`, "8192"},
					code.ProtocolResponses: {`{"backend":{"context_length":32768}}`, "32768"},
					code.ProtocolChat:      {`{}`, "32000"},
				}[client.protocol]
				if err := json.Unmarshal([]byte(expected.models), &attempt.config.Options.Models); err != nil {
					t.Fatal(err)
				}
				r := httptest.NewRequest("POST", "/", nil)
				if client.protocol == code.ProtocolMessages {
					r.URL.RawQuery = "beta=true"
					r.Header.Set("Anthropic-Beta", "client-beta")
				}
				body := []byte(client.body)
				payload, err := buildCodePayload(attempt, r, codeIngress{protocol: client.protocol}, body, body)
				if err != nil {
					t.Fatal(err)
				}
				doc, err := oif.ParseJSON(payload.body, oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				check := func(path, want string) {
					t.Helper()
					value, _ := doc.Lookup(path)
					if value.Raw() != want {
						t.Errorf("%s = %s, want %s in %s", path, value.Raw(), want, payload.body)
					}
				}
				check("/model", `"backend"`)
				check(upstream.tool, `"read_file"`)
				image := "data:image/png;base64," + inlinePNG
				effort := "max"
				if client.protocol == code.ProtocolChat {
					effort = "minimal"
				}
				switch target {
				case wire.Responses:
					check("/instructions", `""`)
					check("/input/0/role", `"developer"`)
					check("/stream", "true")
					check("/store", "false")
				case wire.Gemini:
					image = inlinePNG
					effort = strings.ToUpper(effort)
					if effort == "MAX" {
						effort = "XHIGH"
					}
					check("/project", `"project"`)
					if payload.query != "alt=sse" {
						t.Error(payload.query)
					}
				case wire.Anthropic:
					image = inlinePNG
					if effort == "minimal" {
						effort = "low"
					}
					check("/max_tokens", expected.limit)
					if client.protocol == code.ProtocolResponses {
						check("/tool_choice/disable_parallel_tool_use", "true")
					}
				case wire.Chat:
					check("/stream_options/include_usage", "true")
					if client.protocol == code.ProtocolResponses {
						check("/parallel_tool_calls", "false")
					}
				}
				check(upstream.image, strconv.Quote(image))
				check(upstream.effort, strconv.Quote(effort))
				for _, content := range []string{"Review changes", "Read this", "file contents", "call_1"} {
					if !strings.Contains(string(payload.body), content) {
						t.Errorf("missing %q in %s", content, payload.body)
					}
				}
			})
		}
	}
}

func TestCodeTranslationRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol code.Protocol
		body     string
	}{
		{"any choice of only Anthropic server tools", code.ProtocolMessages, `{"model":"model","max_tokens":4096,"messages":[{"role":"user","content":"hello"}],"tools":[{"type":"web_search_20250305","name":"web_search"}],"tool_choice":{"type":"any"}}`},
		{"forced hosted tool", code.ProtocolResponses, `{"model":"model","input":"hello","tools":[{"type":"web_search"}],"tool_choice":{"type":"web_search"}}`},
		{"required choice of only hosted tools", code.ProtocolResponses, `{"model":"model","input":"hello","tools":[{"type":"web_search"}],"tool_choice":"required"}`},
		{"previous response", code.ProtocolResponses, `{"model":"model","input":"hello","previous_response_id":"resp_1"}`},
		{"several candidates", code.ProtocolChat, `{"model":"model","n":2,"messages":[{"role":"user","content":"hello"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := &codeAttempt{attemptSpec: attemptSpec{model: "model", publicModel: "model", endpoint: adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, auth: code.Authorization{ProjectID: "project"}}}
			body := []byte(tc.body)
			_, err := buildCodePayload(attempt, httptest.NewRequest("POST", "/", nil), codeIngress{protocol: tc.protocol}, body, body)
			if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != 422 || refusal.Code != "code_translation_unsupported_semantics" {
				t.Fatalf("refusal = %v", err)
			}
		})
	}
}

func TestCodeTranslationDropsClientOnlyFields(t *testing.T) {
	codexTools := `"tools":[{"type":"function","name":"exec_command","parameters":{"type":"object"}},{"type":"custom","name":"apply_patch","description":"Apply a patch","format":{"type":"grammar","syntax":"lark","definition":` + wire.QuoteJSON(patchGrammar) + `}},{"type":"namespace","name":"multi_agent_v1","tools":[{"type":"function","name":"close_agent","parameters":{"type":"object"}}]},{"type":"web_search","external_web_access":false}]`
	codexRequest := `{
		"model":"model","stream":true,"store":false,"parallel_tool_calls":true,"tool_choice":"auto",
		"stream_options":{"reasoning_summary_delivery":"sequential_cutoff"},
		"client_metadata":{"turn_id":"turn"},"prompt_cache_key":"session","include":["reasoning.encrypted_content"],
		"reasoning":{"effort":"high"},"input":[
			{"type":"message","id":"msg_1","role":"developer","content":[{"type":"input_text","text":"Review changes"}],
			 "internal_chat_message_metadata_passthrough":{"turn_id":"turn","create_time":123,"content_item_kinds":["text"]}},
			{"type":"message","id":"msg_2","role":"user","content":[{"type":"input_text","text":"Check the diff"}]}
		],` + codexTools + `}`
	codexPresent := []string{"Review changes", "Check the diff", "exec_command", "apply_patch"}
	codexAbsent := []string{"multi_agent_v1", "close_agent", "web_search", "client_metadata", "internal_chat_message_metadata_passthrough", "reasoning_summary_delivery", "sequential_cutoff"}
	for _, tc := range []struct {
		name, body      string
		protocol        code.Protocol
		endpoint        adapter.Endpoint
		present, absent []string
	}{
		{"Codex 0.178.0 to Messages", codexRequest, code.ProtocolResponses, adapter.Endpoint{Protocol: code.ProtocolMessages}, codexPresent, codexAbsent},
		{"Codex 0.178.0 to Chat", codexRequest, code.ProtocolResponses, adapter.Endpoint{Protocol: code.ProtocolChat}, codexPresent, codexAbsent},
		{"Codex 0.178.0 to Gemini", codexRequest, code.ProtocolResponses, adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, codexPresent, append(codexAbsent, "parallel")},
		{"Chat single candidate on Codex", `{"model":"model","n":1,"messages":[{"role":"user","content":"hello"}]}`, code.ProtocolChat, adapter.Endpoint{Protocol: code.ProtocolResponses}, []string{`"hello"`}, []string{`"n":`}},
		{"Chat decimal single candidate on Gemini", `{"model":"model","n":1.0,"messages":[{"role":"user","content":"hello"}]}`, code.ProtocolChat, adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, []string{`"hello"`}, []string{`"n":`}},
		{"Messages parallel opt-out on Gemini", `{"model":"model","max_tokens":64,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"Read","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`, code.ProtocolMessages, adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, []string{`"Read"`}, []string{"parallel"}},
		{"Claude Code context management", `{"model":"model","stream":true,"max_tokens":32000,"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"Read","input_schema":{"type":"object"}}]}`, code.ProtocolMessages, adapter.Endpoint{Protocol: code.ProtocolResponses}, []string{`"Read"`}, []string{"context_management", "clear_thinking"}},
		{"Anthropic server tool dropped cleanly", `{"model":"model","max_tokens":4096,"messages":[{"role":"user","content":"hello"}],"tools":[{"type":"web_search_20250305","name":"web_search"},{"type":"custom","name":"Read","input_schema":{"type":"object"}}]}`, code.ProtocolMessages, adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, []string{`"Read"`}, []string{"web_search"}},
		{"Chat null n on Codex", `{"model":"model","n":null,"messages":[{"role":"user","content":"hello"}]}`, code.ProtocolChat, adapter.Endpoint{Protocol: code.ProtocolResponses}, []string{`"hello"`}, []string{`"n":`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := &codeAttempt{attemptSpec: attemptSpec{model: "model", publicModel: "model", endpoint: tc.endpoint, auth: code.Authorization{ProjectID: "project"}}}
			body := []byte(tc.body)
			payload, err := buildCodePayload(attempt, httptest.NewRequest("POST", "/", nil), codeIngress{protocol: tc.protocol}, body, body)
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range tc.present {
				if !strings.Contains(string(payload.body), text) {
					t.Errorf("missing %s in %s", text, payload.body)
				}
			}
			for _, text := range tc.absent {
				if strings.Contains(string(payload.body), text) {
					t.Errorf("unexpected %s in %s", text, payload.body)
				}
			}
		})
	}
}

func TestCodeTranslationReservesTheDispatchedOutputBound(t *testing.T) {
	codex, _ := adapter.Lookup(code.AdapterCodex)
	openCodeGo, _ := adapter.Lookup(code.AdapterOpenCodeGo)
	for _, tc := range []struct {
		name     string
		vendor   adapter.Vendor
		endpoint adapter.Endpoint
		cap      int64
		output   int64
	}{
		{"Messages keeps the caller cap", adapter.Vendor{}, adapter.Endpoint{Protocol: code.ProtocolMessages}, 128, 128},
		{"Messages without a cap reserves the filled default", adapter.Vendor{}, adapter.Endpoint{Protocol: code.ProtocolMessages}, 0, 32000},
		{"Chat keeps the caller cap", adapter.Vendor{}, adapter.Endpoint{Protocol: code.ProtocolChat}, 128, 128},
		{"Gemini keeps the caller cap", adapter.Vendor{}, adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, 128, 128},
		{"OpenCode Go Responses keeps the caller cap", openCodeGo, adapter.Endpoint{Protocol: code.ProtocolResponses}, 128, 128},
		{"Chat without a cap or model metadata refuses", adapter.Vendor{}, adapter.Endpoint{Protocol: code.ProtocolChat}, 0, 0},
		{"Codex without model metadata refuses", codex, adapter.Endpoint{Protocol: code.ProtocolResponses}, 128, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := map[code.Protocol]code.Protocol{code.ProtocolResponses: code.ProtocolChat}[tc.endpoint.Protocol]
			req := codeRequest{observation: code.Request{Estimate: 100 + tc.cap, OutputCap: tc.cap}, inbound: codeIngress{protocol: cmp.Or(client, code.ProtocolResponses)}}
			_, total, err := codeTarget{adapter: tc.vendor, endpoint: tc.endpoint}.rateDemand(req, "model", true)
			if tc.output == 0 {
				if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Code != "code_output_limit_unavailable" {
					t.Fatalf("total %d, error %v", total, err)
				}
				return
			}
			if err != nil || total != 100+tc.output {
				t.Fatalf("total %d, error %v", total, err)
			}
		})
	}
}

func TestCodeTranslationResponses(t *testing.T) {
	frames := func(events ...string) string { return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n" }
	const chat = `{"id":"reply","model":"backend","choices":[{"index":0,"message":{"role":"assistant","content":"Hello","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	const message = `{"id":"reply","type":"message","model":"backend","role":"assistant","content":[{"type":"text","text":"Hello"},{"type":"tool_use","id":"call_1","name":"lookup","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":2}}`
	const gemini = `{"response":{"responseId":"reply","modelVersion":"backend","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"planning","thought":true},{"text":"Hello"},{"functionCall":{"id":"call_1","name":"lookup","args":{}},"thoughtSignature":"signature"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}}`
	const response = `{"type":"response.completed","response":{"id":"reply","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]},{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`
	for _, tc := range []struct {
		endpoint      adapter.Endpoint
		client        code.Protocol
		unary, stream string
	}{
		{adapter.Endpoint{Protocol: code.ProtocolResponses}, code.ProtocolMessages, "", frames(`{"type":"response.created","response":{"id":"reply","status":"in_progress","output":[]}}`, response)},
		{adapter.Endpoint{Protocol: code.ProtocolMessages}, code.ProtocolResponses, message, frames(
			`{"type":"message_start","message":{"id":"reply","role":"assistant","type":"message","model":"backend","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"lookup","id":"call_1","input":{}}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`,
			`{"type":"message_stop"}`)},
		{adapter.Endpoint{Protocol: code.ProtocolChat}, code.ProtocolMessages, chat, frames(
			`{"id":"reply","model":"backend","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"},"finish_reason":null}]}`,
			`{"id":"reply","model":"backend","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","id":"call_1","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"reply","model":"backend","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`, "[DONE]")},
		{adapter.Endpoint{Protocol: code.ProtocolChat, Target: adapter.TargetAntigravity}, code.ProtocolChat, "", frames(gemini)},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", upstreamFormat(tc.endpoint), stream), func(t *testing.T) {
				a := &codeAttempt{attemptSpec: attemptSpec{endpoint: tc.endpoint, forwarder: newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())}, observer: codeObserver(tc.endpoint, 1)}
				body, mime := tc.stream, "text/event-stream"
				if !stream && tc.unary != "" {
					body, mime = tc.unary, "application/json"
				}
				reply := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}
				w := httptest.NewRecorder()
				deliverCodeResponse(t.Context(), w, httptest.NewRequest("POST", "/", nil), a, reply, code.Request{Operation: code.Operation{Model: "public"}}, codeIngress{protocol: tc.client}, codePayload{translated: true, stream: stream}, nil)
				client := codeFamily(tc.client)
				text, calls, err := func() (string, []json.RawMessage, error) {
					if !stream {
						return protocols.CaptureResponse(client, w.Body.Bytes(), true, true)
					}
					capture := protocols.NewCaptureStream(client, 1<<20, true, true)
					if err := capture.Push(w.Body.Bytes()); err != nil {
						return "", nil, err
					}
					return capture.Finish()
				}()
				if w.Code != 200 || err != nil || text != "Hello" || len(calls) != 1 || !strings.Contains(string(calls[0]), `"lookup"`) {
					t.Fatalf("status %d, text %q, calls %s, error %v, reply %s", w.Code, text, calls, err, w.Body)
				}
				if total := a.end.usage.Total; !a.end.terminal || total == nil || *total != 5 {
					t.Fatalf("settled terminal %t with usage %+v", a.end.terminal, a.end.usage)
				}
			})
		}
	}
}

const patchGrammar = `start: "*** Begin Patch" NEWLINE "*** End Patch"`
const patchInput = "*** Begin Patch\n*** End Patch"

func customPatchRequest(stream bool) []byte {
	return []byte(fmt.Sprintf(`{"model":"public","stream":%t,"max_output_tokens":1024,"tools":[{"type":"custom","name":"apply_patch","description":"Apply a patch","format":{"type":"grammar","syntax":"lark","definition":%s}}],"tool_choice":{"type":"custom","name":"apply_patch"},"input":[{"role":"user","content":"Apply the patch"},{"type":"custom_tool_call","id":"ct_1","status":"completed","call_id":"call_1","name":"apply_patch","input":%s},{"type":"custom_tool_call_output","call_id":"call_1","output":"Patch applied"}]}`, stream, wire.QuoteJSON(patchGrammar), wire.QuoteJSON(patchInput)))
}

func TestCodeTranslationCustomToolRequest(t *testing.T) {
	for _, tc := range []struct {
		protocol                                                code.Protocol
		tool, schema, choice, name, arguments, result, resultID string
	}{
		{code.ProtocolMessages, "/tools/0", "input_schema", "/tool_choice/name", "/messages/1/content/0/name", "/messages/1/content/0/input", "/messages/2/content/0/content/0/text", "/messages/2/content/0/tool_use_id"},
		{code.ProtocolChat, "/tools/0/function", "parameters", "/tool_choice/function/name", "/messages/1/tool_calls/0/function/name", "/messages/1/tool_calls/0/function/arguments", "/messages/2/content", "/messages/2/tool_call_id"},
	} {
		t.Run(string(tc.protocol), func(t *testing.T) {
			a := &codeAttempt{attemptSpec: attemptSpec{model: "backend", publicModel: "public", endpoint: adapter.Endpoint{Protocol: tc.protocol}}}
			body := customPatchRequest(false)
			payload, err := buildCodePayload(a, httptest.NewRequest("POST", "/", nil), codeIngress{protocol: code.ProtocolResponses}, body, body)
			if err != nil {
				t.Fatal(err)
			}
			doc, parseErr := oif.ParseJSON(payload.body, oif.Limits{})
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			field := func(path string) oif.Value {
				value, _ := doc.Lookup(path)
				return value
			}
			input := tc.tool + "/" + tc.schema + "/properties/input"
			for path, want := range map[string]string{tc.tool + "/name": "apply_patch", input + "/type": "string", tc.choice: "apply_patch", tc.name: "apply_patch", tc.resultID: "call_1"} {
				if wire.StringValue(field(path)) != want {
					t.Errorf("%s = %s, want %q", path, field(path).Raw(), want)
				}
			}
			if !strings.Contains(wire.StringValue(field(input+"/description")), patchGrammar) {
				t.Error("missing grammar in", field(input+"/description").Raw())
			}
			args := field(tc.arguments)
			if tc.protocol == code.ProtocolChat {
				parsed, err := oif.ParseJSONString(wire.StringValue(args), oif.Limits{})
				if err != nil || wire.StringValue(wire.Field(parsed.Root(), "input")) != patchInput {
					t.Fatalf("chat call arguments = %s", args.Raw())
				}
				if field(tc.result).Raw() != `"Patch applied"` || field("/messages/2/role").Raw() != `"tool"` {
					t.Fatalf("chat tool result in %s", payload.body)
				}
				return
			}
			if wire.StringValue(wire.Field(args, "input")) != patchInput || field("/messages/2/content/0/type").Raw() != `"tool_result"` || field(tc.result).Raw() != `"Patch applied"` {
				t.Fatalf("messages tool history in %s", payload.body)
			}
		})
	}
}

func TestCodeTranslationCustomToolResponse(t *testing.T) {
	const unary = `{"id":"reply","type":"message","model":"backend","role":"assistant","content":[{"type":"tool_use","id":"call_2","name":"apply_patch","input":{"input":"*** Begin Patch\n*** End Patch"}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":2}}`
	events := []string{
		`{"type":"message_start","message":{"id":"reply","role":"assistant","type":"message","model":"backend","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"apply_patch","id":"call_2","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	}
	for _, tc := range []struct {
		stream         bool
		mime, upstream string
	}{
		{false, "application/json", unary},
		{true, "text/event-stream", "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"},
	} {
		t.Run(tc.mime, func(t *testing.T) {
			endpoint := adapter.Endpoint{Protocol: code.ProtocolMessages}
			a := &codeAttempt{attemptSpec: attemptSpec{model: "backend", publicModel: "public", endpoint: endpoint, forwarder: newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())}, observer: codeObserver(endpoint, 1)}
			request := httptest.NewRequest("POST", "/", nil)
			body := customPatchRequest(tc.stream)
			inbound := codeIngress{protocol: code.ProtocolResponses}
			payload, err := buildCodePayload(a, request, inbound, body, body)
			if err != nil {
				t.Fatal(err)
			}
			reply := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.mime}}, Body: io.NopCloser(strings.NewReader(tc.upstream))}
			w := httptest.NewRecorder()
			deliverCodeResponse(t.Context(), w, request, a, reply, code.Request{Operation: code.Operation{Model: "public"}}, inbound, payload, nil)
			check := func(doc oif.Document, path, input string) {
				t.Helper()
				item, _ := doc.Lookup(path)
				if wire.Field(item, "type").Raw() != `"custom_tool_call"` || wire.Field(item, "name").Raw() != `"apply_patch"` || wire.Field(item, "call_id").Raw() != `"call_2"` || wire.Field(item, "input").Raw() != wire.QuoteJSON(input) || wire.Present(wire.Field(item, "arguments")) {
					t.Fatalf("unexpected custom call at %s in %s", path, doc.Raw())
				}
			}
			if !tc.stream {
				doc, err := oif.ParseJSON(w.Body.Bytes(), oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				check(doc, "/output/0", patchInput)
				return
			}
			seen := map[string]bool{}
			streamErr := sse.Decode(w.Body, w.Body.Len(), func(frame sse.Frame) error {
				doc, err := oif.ParseJSONString(frame.Data, oif.Limits{})
				if err != nil {
					return err
				}
				kind := wire.StringValue(wire.Field(doc.Root(), "type"))
				if frame.Event == nil || *frame.Event != kind {
					t.Fatalf("event name disagrees with %s", frame.Data)
				}
				seen[kind] = true
				switch kind {
				case "response.function_call_arguments.delta", "response.function_call_arguments.done":
					t.Fatalf("unexpected event %s", kind)
				case "response.output_item.added":
					check(doc, "/item", "")
				case "response.custom_tool_call_input.done":
					if wire.StringValue(wire.Field(doc.Root(), "input")) != patchInput {
						t.Fatal(frame.Data)
					}
				case "response.output_item.done":
					check(doc, "/item", patchInput)
				case "response.completed":
					check(doc, "/response/output/0", patchInput)
				}
				return nil
			})
			if streamErr != nil {
				t.Fatal(streamErr)
			}
			for _, kind := range []string{"response.output_item.added", "response.custom_tool_call_input.done", "response.output_item.done", "response.completed"} {
				if !seen[kind] {
					t.Error("missing", kind)
				}
			}
		})
	}
}

func carrierAttempt(upstream code.Protocol, vendor code.Adapter, apiKey string) *codeAttempt {
	endpoint := adapter.Endpoint{Protocol: upstream}
	f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
	f.digester = secrets.NewAuthKey(make([]byte, 32), "test")
	a := &codeAttempt{attemptSpec: attemptSpec{adapter: vendor, endpoint: endpoint, model: "backend", publicModel: "backend", forwarder: f}, observer: codeObserver(endpoint, 1)}
	a.permit.Binding = code.Binding{RouteID: "route", APIKeyID: apiKey}
	a.permit.Account.ID = "account"
	return a
}

func carrierStream(t *testing.T, a *codeAttempt, client code.Protocol, body string, events ...string) []oif.Document {
	t.Helper()
	r := httptest.NewRequest("POST", "/", nil)
	inbound := codeIngress{protocol: client}
	p, err := buildCodePayload(a, r, inbound, []byte(body), []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	reply := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + strings.Join(events, "\n\ndata: ") + "\n\n"))}
	w := httptest.NewRecorder()
	deliverCodeResponse(t.Context(), w, r, a, reply, code.Request{Operation: code.Operation{Model: "backend"}}, inbound, p, nil)
	var docs []oif.Document
	if err := sse.Decode(w.Body, w.Body.Len(), func(frame sse.Frame) error {
		doc, err := oif.ParseJSONString(frame.Data, oif.Limits{})
		if err != nil {
			return err
		}
		docs = append(docs, doc)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return docs
}

func carrierContinuation(t *testing.T, a *codeAttempt, client wire.Format, body string) oif.Document {
	t.Helper()
	p, err := codeTranslate(a, httptest.NewRequest("POST", "/", nil), client, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := oif.ParseJSON(p.body, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestMessagesCarrierRestoresCodexReasoning(t *testing.T) {
	a := carrierAttempt(code.ProtocolResponses, code.AdapterCodex, "key")
	const reasoning = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"native-1"}`
	const call = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{}"}`
	frames := carrierStream(t, a, code.ProtocolMessages, `{"model":"backend","max_tokens":1024,"messages":[{"role":"user","content":"lookup"}],"stream":true}`,
		`{"type":"response.created","response":{"id":"reply","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","summary":[],"id":"rs_1"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":`+reasoning+`}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":""}}`,
		`{"type":"response.output_item.done","output_index":1,"item":`+call+`}`,
		`{"type":"response.completed","response":{"id":"reply","status":"completed","output":[`+reasoning+","+call+`],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`)
	var signature string
	for i, doc := range frames {
		sig, _ := doc.Lookup("/delta/signature")
		if !strings.HasPrefix(wire.StringValue(sig), protocols.ReplayPrefix) {
			continue
		}
		signature = sig.Raw()
		if i < 1 || i+1 >= len(frames) {
			t.Fatal("incomplete thinking block")
		}
		start, _ := frames[i-1].Lookup("/content_block/type")
		index, _ := doc.Lookup("/index")
		if start.Raw() != `"thinking"` || !slices.ContainsFunc(frames[i+1:], func(frame oif.Document) bool {
			return wire.Field(frame.Root(), "type").Raw() == `"content_block_stop"` && wire.Field(frame.Root(), "index").Raw() == index.Raw()
		}) {
			t.Fatal("misplaced carrier")
		}
	}
	if signature == "" {
		t.Fatalf("missing signature in %v", frames)
	}
	body := `{"model":"backend","max_tokens":1024,"messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"tool_use","name":"lookup","id":"call_1","input":{}},{"type":"thinking","thinking":"","signature":` + signature + `}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]}]}`
	doc := carrierContinuation(t, a, wire.Anthropic, body)
	item, _ := doc.Lookup("/input/1")
	id, _ := doc.Lookup("/input/2/call_id")
	if wire.Field(item, "encrypted_content").Raw() != `"native-1"` || wire.Field(item, "id").Raw() != `"rs_1"` || id.Raw() != `"call_1"` {
		t.Fatal(doc.Raw())
	}
	other := carrierContinuation(t, carrierAttempt(code.ProtocolResponses, code.AdapterCodex, "other"), wire.Anthropic, body)
	if strings.Contains(other.Raw(), "native-1") {
		t.Fatal("restored across API keys")
	}
	moved := carrierAttempt(code.ProtocolResponses, code.AdapterCodex, "key")
	moved.permit.Account.ID = "moved"
	if strings.Contains(carrierContinuation(t, moved, wire.Anthropic, body).Raw(), "native-1") {
		t.Fatal("restored on another account")
	}
}

func TestCarrierKeepsReasoningBeforeItsCallFromTerminalOutput(t *testing.T) {
	a := carrierAttempt(code.ProtocolResponses, code.AdapterCodex, "key")
	const output = `[{"type":"reasoning","id":"rs_a","summary":[],"encrypted_content":"native-a"},{"type":"function_call","id":"fc_a","call_id":"call_a","name":"lookup","arguments":"{}"},{"type":"reasoning","id":"rs_b","summary":[],"encrypted_content":"native-b"},{"type":"function_call","id":"fc_b","call_id":"call_b","name":"lookup","arguments":"{}"}]`
	frames := carrierStream(t, a, code.ProtocolMessages, `{"model":"backend","max_tokens":1024,"messages":[{"role":"user","content":"lookup"}],"stream":true}`,
		`{"type":"response.created","response":{"id":"reply","status":"in_progress","output":[]}}`,
		`{"type":"response.completed","response":{"id":"reply","status":"completed","output":`+output+`,"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`)
	signature := ""
	for _, doc := range frames {
		if sig, _ := doc.Lookup("/delta/signature"); strings.HasPrefix(wire.StringValue(sig), protocols.ReplayPrefix) {
			signature = sig.Raw()
		}
	}
	if signature == "" {
		t.Fatalf("missing carrier in %v", frames)
	}
	body := `{"model":"backend","max_tokens":1024,"messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"tool_use","name":"lookup","id":"call_a","input":{}},{"type":"tool_use","name":"lookup","id":"call_b","input":{}},{"type":"thinking","thinking":"","signature":` + signature + `}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_a","content":"a"},{"type":"tool_result","tool_use_id":"call_b","content":"b"}]}]}`
	input, _ := carrierContinuation(t, a, wire.Anthropic, body).Lookup("/input")
	order := slices.Collect(func(yield func(string) bool) {
		for _, item := range input.Elements() {
			if !yield(wire.StringValue(wire.Field(item, "encrypted_content")) + wire.StringValue(wire.Field(item, "call_id"))) {
				return
			}
		}
	})
	if !slices.Equal(order[1:5], []string{"native-a", "call_a", "native-b", "call_b"}) {
		t.Fatalf("restored order %v in %s", order, input.Raw())
	}
}

func TestResponsesCarrierRestoresMessagesThinking(t *testing.T) {
	a := carrierAttempt(code.ProtocolMessages, code.AdapterClaude, "key")
	const request = `{"model":"backend","stream":true,"include":["reasoning.encrypted_content"],"reasoning":{"effort":"high"},"tools":[{"type":"custom","name":"patch"}],"input":[{"role":"user","content":"patch"}]}`
	frames := carrierStream(t, a, code.ProtocolResponses, request,
		`{"type":"message_start","message":{"id":"reply","role":"assistant","type":"message","model":"backend","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"t"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"patch","id":"toolu_1","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"input\":\"edit\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`)
	if len(frames) < 4 {
		t.Fatalf("missing terminal frames: %v", frames)
	}
	last := frames[len(frames)-1]
	output, _ := last.Lookup("/response/output")
	item := output.Elem(0)
	if !strings.HasPrefix(wire.StringValue(wire.Field(item, "encrypted_content")), protocols.ReplayPrefix) {
		t.Fatal(last.Raw())
	}
	var call string
	for _, entry := range output.Elements() {
		if wire.Field(entry, "type").Raw() == `"custom_tool_call"` && wire.Field(entry, "call_id").Raw() == `"toolu_1"` {
			call = entry.Raw()
		}
	}
	if call == "" {
		t.Fatal(last.Raw())
	}
	found := false
	for i, frame := range frames {
		seq, _ := wire.FieldCount(frame.Root(), "sequence_number")
		if int(seq) != i {
			t.Fatalf("bad sequence number at %d", i)
		}
		if wire.Field(frame.Root(), "type").Raw() == `"response.output_item.done"` && wire.Field(frame.Root(), "output_index").Raw() == "0" {
			found = wire.Field(frame.Root(), "item").Raw() == item.Raw()
		}
	}
	if !found || wire.Field(item, "summary").Len() != 1 {
		t.Fatal("streamed reasoning disagrees with the terminal snapshot")
	}
	body := strings.TrimSuffix(request, "]}") + "," + item.Raw() + "," + call + `,{"type":"custom_tool_call_output","call_id":"toolu_1","output":"ok"}]}`
	doc := carrierContinuation(t, a, wire.Responses, body)
	block, _ := doc.Lookup("/messages/1/content/0")
	anchor, _ := doc.Lookup("/messages/1/content/1/id")
	if _, ok := doc.Lookup("/thinking"); !ok || wire.Field(block, "thinking").Raw() != `"t"` || wire.Field(block, "signature").Raw() != `"sig-1"` || wire.Field(block, "type").Raw() != `"thinking"` || anchor.Raw() != `"toolu_1"` {
		t.Fatal(doc.Raw())
	}
}

func TestCarrierKeepsInterleavedThinkingBeforeItsToolUse(t *testing.T) {
	a := carrierAttempt(code.ProtocolMessages, code.AdapterClaude, "key")
	const request = `{"model":"backend","stream":true,"include":["reasoning.encrypted_content"],"reasoning":{"effort":"high"},"input":[{"role":"user","content":"lookup"}]}`
	block := func(index int, kind, fields string) string {
		return fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":%q%s}}`, index, kind, fields)
	}
	frames := carrierStream(t, a, code.ProtocolResponses, request,
		`{"type":"message_start","message":{"id":"reply","role":"assistant","type":"message","model":"backend","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		block(0, "thinking", `,"thinking":"a","signature":"sig-a"`), `{"type":"content_block_stop","index":0}`,
		block(1, "tool_use", `,"id":"toolu_a","name":"lookup","input":{}`), `{"type":"content_block_stop","index":1}`,
		block(2, "thinking", `,"thinking":"b","signature":"sig-b"`), `{"type":"content_block_stop","index":2}`,
		block(3, "tool_use", `,"id":"toolu_b","name":"lookup","input":{}`), `{"type":"content_block_stop","index":3}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`)
	output, _ := frames[len(frames)-1].Lookup("/response/output")
	calls := slices.Collect(func(yield func(string) bool) {
		for _, item := range output.Elements() {
			if !yield(item.Raw()) {
				return
			}
		}
	})
	outputs := `{"type":"function_call_output","call_id":"toolu_a","output":"a"},{"type":"function_call_output","call_id":"toolu_b","output":"b"}`
	body := strings.TrimSuffix(request, "]}") + "," + strings.Join(calls, ",") + "," + outputs + "]}"
	content, _ := carrierContinuation(t, a, wire.Responses, body).Lookup("/messages/1/content")
	order := slices.Collect(func(yield func(string) bool) {
		for _, entry := range content.Elements() {
			if !yield(wire.StringValue(wire.Field(entry, "signature")) + wire.StringValue(wire.Field(entry, "id"))) {
				return
			}
		}
	})
	if !slices.Equal(order, []string{"sig-a", "toolu_a", "sig-b", "toolu_b"}) {
		t.Fatalf("restored order %v in %s", order, content.Raw())
	}
}

func TestMissingCarrierKeepsAdaptiveThinkingForToolContinuation(t *testing.T) {
	a := carrierAttempt(code.ProtocolMessages, code.AdapterClaude, "key")
	for _, item := range []string{"", `{"type":"reasoning","encrypted_content":"` + protocols.ReplayPrefix + `tampered","summary":[]},`} {
		doc := carrierContinuation(t, a, wire.Responses, `{"model":"backend","reasoning":{"effort":"high"},"input":[{"role":"user","content":"lookup"},`+item+`{"type":"function_call","call_id":"toolu_1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"toolu_1","output":"ok"}]}`)
		id, _ := doc.Lookup("/messages/1/content/0/id")
		if mode, _ := doc.Lookup("/thinking/type"); mode.Raw() != `"adaptive"` || id.Raw() != `"toolu_1"` {
			t.Fatal(doc.Raw())
		}
	}
}

func TestNativeMessagesStripsCarrier(t *testing.T) {
	a := carrierAttempt(code.ProtocolMessages, code.AdapterClaude, "key")
	a.config.Endpoint = "http://127.0.0.1"
	body := []byte(`{"model":"backend","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + protocols.ReplayPrefix + `echoed"},{"type":"thinking","thinking":"native","signature":"signed"},{"type":"text","text":"ok"}]}]}`)
	request := httptest.NewRequest("POST", "/", nil)
	request.Header.Set("Content-Encoding", "gzip")
	raw := gzipBytes(t, body)
	request.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	p, err := buildCodePayload(a, request, codeIngress{protocol: code.ProtocolMessages}, raw, body)
	if err != nil {
		t.Fatal(err)
	}
	cloaked, err := a.cloakRequest(request, p, false, false)
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := buildCodeHTTPRequest(t.Context(), request, a, p, cloaked, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upstream.Body.Close() }()
	data, err := io.ReadAll(upstream.Body)
	if err != nil || upstream.Header.Get("Content-Encoding") != "" || upstream.Header.Get("Content-Length") != "" || strings.Contains(string(data), protocols.ReplayPrefix) || !strings.Contains(string(data), `"signature":"signed"`) {
		t.Fatalf("upstream headers %v body %s, err %v", upstream.Header, data, err)
	}
	paid, rewritten, err := (&paidAttempt{model: "backend", publicModel: "backend"}).requestBody(codeRequest{raw: raw, body: body, inbound: codeIngress{protocol: code.ProtocolMessages}})
	if err != nil || !rewritten || strings.Contains(string(paid), protocols.ReplayPrefix) || !strings.Contains(string(paid), `"signature":"signed"`) {
		t.Fatalf("paid body %s rewritten %t, err %v", paid, rewritten, err)
	}
}

func TestAntigravityResultAllowsGroundingAndExtendedPartFields(t *testing.T) {
	body := []byte(`{"response":{"candidates":[{"groundingMetadata":{"webSearchQueries":["go"]},"content":{"parts":[{"text":"hi","executableCode":{"code":"1+1"}},{"functionCall":{"id":"c1","name":"f","args":{},"willContinue":true}}]}}]}}`)
	out, err := antigravityResult(body)
	if err != nil || !strings.Contains(string(out), `"groundingMetadata"`) {
		t.Fatalf("antigravityResult = (%s, %v), want unwrapped response", out, err)
	}
}
