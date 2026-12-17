package reasoning_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/tests/fixtures"
)

type digester struct{}

func (digester) Digest(p secrets.DigestPurpose, owner string) []byte {
	sum := sha256.Sum256([]byte(p.String() + owner))
	return sum[:]
}

func document(t *testing.T, body string) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(body, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func value(t *testing.T, doc oif.Document, path string) oif.Value {
	t.Helper()
	v, ok := doc.Lookup(path)
	if !ok {
		t.Fatalf("missing %s in %s", path, doc.Raw())
	}
	return v
}

func owner(client, upstream wire.Format) reasoning.Owner {
	return reasoning.Owner{Route: "route", Key: "key", Account: "account", Client: client, Upstream: upstream, Serving: oif.ServingIdentity{Model: "backend"}}
}

func translated(t *testing.T, o reasoning.Owner, body string, optIn bool) (oif.Document, protocols.ResponseCodec, *reasoning.Session) {
	t.Helper()
	request, err := protocols.Parse(o.Client, []byte(body), "route")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _, err := protocols.EncodeTarget(request, o.Upstream, string(o.Upstream), o.Vendor, "backend", nil)
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{}
	if optIn {
		headers.Set("X-OLP-Client-Contract", reasoning.ChatContract)
	}
	native, session, err := reasoning.Prepare(digester{}, o, request.OIF().Document(), document(t, string(encoded)), headers, 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := wire.NewRequest(o.Upstream, "route", false, native)
	if err != nil {
		t.Fatal(err)
	}
	return native, protocols.PrepareResponse(r, request, "route", "").WithReplay(session.Replay()), session
}

const messagesReply = `{"id":"reply","type":"message","role":"assistant","model":"backend","content":[{"type":"thinking","thinking":"","signature":"private-sig"},{"type":"redacted_thinking","data":"private-data"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`
const start = `{"model":"route","store":false,"max_output_tokens":200,"instructions":"guide","input":[{"role":"user","content":"hello"}`
const next = `,{"role":"user","content":"continue"}]}`

func TestReasoningCarrier(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Anthropic)
	_, codec, _ := translated(t, o, start+"]}", true)
	out, err := codec.Project([]byte(messagesReply))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Body, []byte("private-")) {
		t.Fatal("native state escaped")
	}
	output := value(t, document(t, string(out.Body)), "/output")
	token := wire.StringValue(wire.Field(output.Elem(1), "encrypted_content"))
	if !strings.HasPrefix(token, protocols.ReplayPrefix) {
		t.Fatal("no state without include")
	}
	body := start + "," + strings.Trim(output.Raw(), "[]") + next
	valid, _, _ := translated(t, o, body, true)
	if value(t, valid, "/messages/1/content").Raw() != value(t, document(t, messagesReply), "/content").Raw() {
		t.Fatalf("assistant turn changed: %s", valid.Raw())
	}
	for _, test := range []struct{ name, from, to string }{
		{"system", "guide", "changed"}, {"user", "hello", "edit"}, {"reply", "answer", "different"}, {"tampered", token, token[:len(token)-2] + "x"}, {"oversize", token, protocols.ReplayPrefix + strings.Repeat("x", 400000)},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkDropped(t, o, strings.Replace(body, test.from, test.to, 1))
		})
	}
	for _, change := range []func(*reasoning.Owner){
		func(o *reasoning.Owner) { o.Account = "other" }, func(o *reasoning.Owner) { o.EndUser = "other" }, func(o *reasoning.Owner) { o.Key = "other" }, func(o *reasoning.Owner) { o.Route = "other" }, func(o *reasoning.Owner) { o.Serving.Model = "other" }, func(o *reasoning.Owner) { o.Serving.ProviderID = "other" }, func(o *reasoning.Owner) { o.Vendor = "other" },
	} {
		other := o
		change(&other)
		checkDropped(t, other, body)
	}
	second, _, _ := translated(t, o, strings.Replace(body, "continue", "a new task", 1), true)
	if !strings.Contains(second.Raw(), "private-data") {
		t.Fatal("appending a different message invalidated earlier state")
	}
}

func checkDropped(t *testing.T, o reasoning.Owner, body string) {
	t.Helper()
	doc, _, session := translated(t, o, body, true)
	h := http.Header{}
	session.Headers(h)
	if h.Get(reasoning.Header) != "dropped" || strings.Contains(doc.Raw(), "private-") || strings.Contains(doc.Raw(), "olpr") || !strings.Contains(doc.Raw(), "continue") {
		t.Fatal("unusable state should be dropped and reported while keeping the conversation")
	}
}

func TestTranslatedClientReplayFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		client                                wire.Format
		request, tokenPath, replyPath, follow string
	}{
		{wire.Chat, `{"model":"route","max_completion_tokens":100,"messages":[{"role":"user","content":"hi"}`, "/choices/0/message/olp/reasoning_state", "/choices/0/message", `,{"role":"user","content":"next"}]}`},
		{wire.Gemini, `{"generationConfig":{"maxOutputTokens":100,"thinkingConfig":{"includeThoughts":false}},"contents":[{"role":"user","parts":[{"text":"hi"}]}`, "/candidates/0/content/parts/1/thoughtSignature", "/candidates/0/content", `,{"role":"user","parts":[{"text":"next"}]}]}`},
	} {
		t.Run(string(tc.client), func(t *testing.T) {
			o := owner(tc.client, wire.Anthropic)
			_, codec, _ := translated(t, o, tc.request+"]}", true)
			out, err := codec.Project([]byte(messagesReply))
			if err != nil {
				t.Fatal(err)
			}
			doc := document(t, string(out.Body))
			token := wire.StringValue(value(t, doc, tc.tokenPath))
			if tc.client == wire.Gemini {
				decoded, err := base64.StdEncoding.DecodeString(token)
				if err != nil {
					t.Fatal(err)
				}
				token = string(decoded)
			}
			if !strings.HasPrefix(token, protocols.ReplayPrefix) {
				t.Fatal("invalid replay token")
			}
			follow := tc.request + "," + value(t, doc, tc.replyPath).Raw() + tc.follow
			restored, _, _ := translated(t, o, follow, true)
			if !strings.Contains(restored.Raw(), "private-sig") {
				t.Fatalf("missing replay: %s", restored.Raw())
			}
			clean, changed, err := protocols.StripReplay(document(t, follow), tc.client)
			if err != nil || !changed || !strings.Contains(clean.Raw(), "answer") || strings.Contains(clean.Raw(), "reasoning_state") || strings.Contains(clean.Raw(), "thoughtSignature") {
				t.Fatalf("native cleanup: %s, %v", clean.Raw(), err)
			}
			if tc.client == wire.Chat {
				_, plain, _ := translated(t, o, tc.request+"]}", false)
				body, err := plain.Project([]byte(messagesReply))
				if err != nil || bytes.Contains(body.Body, []byte("reasoning_state")) {
					t.Fatal("unnegotiated Chat received state")
				}
				lost, _, _ := translated(t, o, follow, false)
				if strings.Contains(lost.Raw(), "private-sig") {
					t.Fatal("unnegotiated Chat replayed state")
				}
			}
		})
	}
}

func TestProviderReplayPreservesOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family               wire.Format
		vendor, reply, check string
	}{
		{wire.Gemini, "gemini", `{"candidates":[{"content":{"role":"model","parts":[{"text":"plan","thought":true},{"text":"answer"},{"text":"","thoughtSignature":"private-signature"}]},"finishReason":"STOP"}]}`, "/contents/1/parts/2/thoughtSignature"},
		{wire.Bedrock, "amazon-bedrock", `{"output":{"message":{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"plan","signature":"private-signature"}}},{"reasoningContent":{"redactedContent":"c2VhbGVk"}},{"text":"answer"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`, "/messages/1/content/0/reasoningContent/reasoningText/signature"},
		{wire.Chat, "deepseek", `{"id":"reply","choices":[{"index":0,"message":{"role":"assistant","content":"answer","reasoning_content":"plan"},"finish_reason":"stop"}]}`, "/messages/2/reasoning_content"},
		{wire.Chat, "dashscope", `{"id":"reply","choices":[{"index":0,"message":{"role":"assistant","content":"answer","reasoning_content":"plan","encrypted_content":"private-signature"},"finish_reason":"stop"}]}`, "/messages/2/encrypted_content"},
		{wire.Chat, "openrouter", `{"id":"reply","choices":[{"index":0,"message":{"role":"assistant","content":"answer","reasoning_details":[{"type":"reasoning.summary","summary":"plan"},{"type":"reasoning.encrypted","data":"private-signature"}]},"finish_reason":"stop"}]}`, "/messages/2/reasoning_details/1/data"},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			o := owner(wire.Responses, tc.family)
			o.Vendor = tc.vendor
			_, codec, _ := translated(t, o, start+"]}", true)
			out, err := codec.Project([]byte(tc.reply))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(out.Body, []byte("private-signature")) || !bytes.Contains(out.Body, []byte(`"text":"plan"`)) {
				t.Fatalf("projected %s", out.Body)
			}
			output := value(t, document(t, string(out.Body)), "/output")
			doc, _, _ := translated(t, o, start+","+strings.Trim(output.Raw(), "[]")+next, true)
			want := "private-signature"
			if tc.vendor == "deepseek" {
				want = "plan"
			}
			if got := wire.StringValue(value(t, doc, tc.check)); got != want {
				t.Errorf("restored %q", got)
			}
		})
	}
}

func TestReplayAggregatedSignatureOnlyPart(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Gemini)
	_, codec, _ := translated(t, o, start+"]}", true)
	stream, err := fixtures.Files.ReadFile("streams/gemini-generate-content-reasoning.sse")
	if err != nil {
		t.Fatal(err)
	}
	out, err := codec.Aggregate(bytes.NewReader(stream), 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	output := value(t, document(t, string(out.Body)), "/output")
	doc, _, _ := translated(t, o, start+","+strings.Trim(output.Raw(), "[]")+next, true)
	if value(t, doc, "/contents/1/parts/0/thoughtSignature").Raw() != `"opaque-signature"` || !json.Valid(doc.Bytes()) {
		t.Fatal(doc.Raw())
	}
}

func TestReplayChecksEachConversationPrefix(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Anthropic)
	const first = `{"model":"route","max_output_tokens":128,"tools":[{"type":"function","name":"check","description":"lookup","parameters":{"type":"object"}}],"input":[{"role":"user","content":"start"}`
	const call = `{"type":"message","id":"first","role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"signed-first"},{"type":"tool_use","name":"check","id":"same","input":{"a":1,"b":2}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":3}}`
	round := func(request, reply string) string {
		t.Helper()
		_, codec, _ := translated(t, o, request+"]}", false)
		out, err := codec.Project([]byte(reply))
		if err != nil {
			t.Fatal(err)
		}
		return request + "," + strings.Trim(value(t, document(t, string(out.Body)), "/output").Raw(), "[]")
	}
	withResult := round(first, call) + `,{"type":"function_call_output","call_id":"same","output":"result-one"}`
	history := round(withResult, messagesReply) + next
	for _, tc := range []struct {
		name, before, after string
		first, second       bool
	}{
		{"unchanged", "nothing", "nothing", true, true},
		{"formatting", `"role":"user","content":"start"`, `"content": "start", "role": "user"`, true, true},
		{"tool declaration", "lookup", "other", false, false},
		{"argument", `\"b\":2`, `\"b\":3`, false, false},
		{"tool result", "result-one", "result-two", true, false},
		{"earlier message", "start", "edited", false, false},
		{"modified summary", `"text":"plan"`, `"text":"edited"`, false, false},
		{"last answer", "answer", "edited", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native, _, session := translated(t, o, strings.Replace(history, tc.before, tc.after, 1), false)
			if strings.Contains(native.Raw(), "signed-first") != tc.first || strings.Contains(native.Raw(), "private-sig") != tc.second || strings.Count(native.Raw(), `"type":"tool_use"`) != 1 {
				t.Fatalf("wrong replay: %s", native.Raw())
			}
			headers := http.Header{}
			session.Headers(headers)
			if (headers.Get(reasoning.Header) == "dropped") == tc.second {
				t.Fatal("unexpected replay diagnostic")
			}
		})
	}
}

func TestReplayPerStreamedCandidate(t *testing.T) {
	t.Parallel()
	o := owner(wire.Chat, wire.Gemini)
	const chat = `{"model":"route","n":2,"stream":true,"messages":[{"role":"user","content":"question"}`
	_, codec, _ := translated(t, o, chat+"]}", true)
	events := "data: " + `{"responseId":"multi","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"A"}]}},{"index":1,"content":{"role":"model","parts":[{"text":"B"}]}}]}` + "\n\n" +
		"data: " + `{"responseId":"multi","candidates":[{"index":1,"content":{"role":"model","parts":[{"text":"","thoughtSignature":"opaque-b"}]},"finishReason":"STOP"},{"index":0,"content":{"role":"model","parts":[{"text":"","thoughtSignature":"opaque-a"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}` + "\n\n"
	var state [2]string
	_, err := codec.Stream(strings.NewReader(events), 1<<20, func(frame []byte) error {
		if bytes.Contains(frame, []byte("opaque-")) {
			t.Fatal("leaked native signature")
		}
		if bytes.Contains(frame, []byte("reasoning_state")) {
			doc := document(t, strings.TrimSpace(strings.TrimPrefix(string(frame), "data: ")))
			i, _ := wire.Position(value(t, doc, "/choices/0/index"))
			state[i] = value(t, doc, "/choices/0/delta/olp/reasoning_state").Raw()
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"A", "B"} {
		request := chat + `,{"role":"assistant","content":"` + text + `","olp":{"reasoning_state":` + state[i] + `}},{"role":"user","content":"more"}]}`
		doc, _, _ := translated(t, o, request, true)
		if got := wire.StringValue(value(t, doc, "/contents/1/parts/1/thoughtSignature")); got != "opaque-"+strings.ToLower(text) {
			t.Fatalf("candidate %d restored %s", i, got)
		}
	}
}

func TestReplayUsesCompletedSnapshotsAndPreservesPhase(t *testing.T) {
	t.Parallel()
	o := owner(wire.Anthropic, wire.Responses)
	const input = `{"model":"route","max_tokens":100,"thinking":{"type":"adaptive","display":"omitted"},"messages":[{"role":"user","content":"hi"}`
	_, codec, _ := translated(t, o, input+"]}", true)
	const state = `{"type":"reasoning","id":"rs_a","summary":[{"type":"summary_text","text":"hidden"}],"encrypted_content":"complete-state"}`
	const commentary = `{"type":"message","role":"assistant","id":"msg_a","phase":"commentary","content":[{"type":"output_text","text":"before"}]}`
	const answer = `{"type":"message","role":"assistant","id":"msg_b","phase":"final_answer","content":[{"type":"output_text","text":"after"}]}`
	events := "data: " + strings.Join([]string{
		`{"type":"response.created","response":{"id":"resp","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + commentary + `}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"reasoning","id":"rs_a","summary":[],"encrypted_content":"partial-state"}}`,
		`{"type":"response.completed","response":{"id":"resp","status":"completed","output":[` + commentary + "," + state + "," + answer + `],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`,
	}, "\n\ndata: ") + "\n\n"
	out, err := codec.Aggregate(strings.NewReader(events), 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Body, []byte("hidden")) || bytes.Contains(out.Body, []byte("-state")) || out.OutputText != "beforeafter" {
		t.Fatalf("wrong channels: %s", out.Body)
	}
	content := value(t, document(t, string(out.Body)), "/content")
	body := input + `,{"role":"assistant","content":` + content.Raw() + `},{"role":"user","content":"next"}]}`
	native, _, _ := translated(t, o, body, true)
	for i, want := range []string{commentary, state, answer} {
		if got := value(t, native, "/input").Elem(i + 1); !bytes.Equal(canonical.Encode(got), canonical.Encode(document(t, want).Root())) {
			t.Fatalf("lost item %d in %s", i, native.Raw())
		}
	}
}

func TestReplayDropsOversizedStateAndReportsProviderRemoval(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Anthropic)
	for _, tc := range []struct{ name, reply string }{
		{"oversize", strings.Replace(messagesReply, "private-sig", strings.Repeat("s", protocols.MaxReplayBytes), 1)},
		{"provider", strings.Replace(messagesReply, `"content":`, `"input_transformations":[{"type":"thinking_dropped","reason":"prefix_binding_mismatch"}],"content":`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, codec, s := translated(t, o, start+"]}", true)
			out, err := codec.Project([]byte(tc.reply))
			if err != nil {
				t.Fatal(err)
			}
			h := http.Header{}
			s.Headers(h)
			if h.Get(reasoning.Header) != "dropped" || !bytes.Contains(out.Body, []byte("answer")) || tc.name == "oversize" && bytes.Contains(out.Body, []byte("encrypted_content")) {
				t.Fatalf("state loss not reported safely: %v %d bytes", h, len(out.Body))
			}
		})
	}
}

func TestReplayWithMovingPromptCacheMarker(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Anthropic)
	source := document(t, start+"]}")
	first := document(t, `{"system":[{"type":"text","text":"guide"}],"messages":[{"role":"user","content":[{"text":"hello","type":"text","cache_control":{"type":"ephemeral"}}]}]}`)
	native, session, err := reasoning.Prepare(digester{}, o, source, first, nil, 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := wire.NewRequest(wire.Anthropic, "route", false, native)
	if err != nil {
		t.Fatal(err)
	}
	caller, err := wire.NewRequest(wire.Responses, "route", false, source)
	if err != nil {
		t.Fatal(err)
	}
	out, err := protocols.PrepareResponse(r, caller, "route", "").WithReplay(session.Replay()).Project([]byte(messagesReply))
	if err != nil {
		t.Fatal(err)
	}
	output := value(t, document(t, string(out.Body)), "/output")
	doc, _, _ := translated(t, o, start+","+strings.Trim(output.Raw(), "[]")+next, true)
	if !strings.Contains(doc.Raw(), "private-sig") {
		t.Fatalf("prompt cache marker invalidated history: %s", doc.Raw())
	}
}

func TestFragmentedSignatureAndChatCiphertext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source       wire.Format
		vendor, path string
		frames       []string
	}{
		{wire.Anthropic, "anthropic", "/messages/1/content/0/signature", []string{
			`{"type":"message_start","message":{"id":"reply","type":"message","role":"assistant","content":[],"usage":{"input_tokens":2,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque-"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"state"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"answer"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`,
			`{"type":"message_stop"}`,
		}},
		{wire.Chat, "openrouter", "/messages/2/reasoning_details/0/data", []string{
			`{"id":"reply","choices":[{"index":0,"delta":{"role":"assistant","reasoning":"plan"}}]}`,
			`{"id":"reply","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","index":0,"data":"opaque-state"}]}}]}`,
			`{"id":"reply","choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`,
			`{"id":"reply","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":4,"total_tokens":6}}`, "[DONE]",
		}},
		{wire.Chat, "dashscope", "/messages/2/encrypted_content", []string{
			`{"id":"reply","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"plan"}}]}`,
			`{"id":"reply","choices":[{"index":0,"delta":{"encrypted_content":"opaque-state"}}]}`,
			`{"id":"reply","choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`,
			`{"id":"reply","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":4,"total_tokens":6}}`, "[DONE]",
		}},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			o := owner(wire.Responses, tc.source)
			o.Vendor = tc.vendor
			_, codec, _ := translated(t, o, start+"]}", false)
			input := "data: " + strings.Join(tc.frames, "\n\ndata: ") + "\n\n"
			out, err := codec.Aggregate(strings.NewReader(input), 1<<20, nil)
			if err != nil || out.ReasoningText != "plan" || out.OutputText != "answer" || out.Usage == nil || out.Usage.TotalTokens != 6 || bytes.Contains(out.Body, []byte("opaque-")) || !bytes.Contains(out.Body, []byte(`"text":"plan"`)) {
				t.Fatalf("incorrect aggregation %v %v", out, err)
			}
			output := value(t, document(t, string(out.Body)), "/output")
			doc, _, _ := translated(t, o, start+","+strings.Trim(output.Raw(), "[]")+next, false)
			if value(t, doc, tc.path).Raw() != `"opaque-state"` {
				t.Fatalf("missing state in %s", doc.Raw())
			}
		})
	}
}

func TestGeminiStreamReplaysToolBeforeText(t *testing.T) {
	t.Parallel()
	o := owner(wire.Gemini, wire.Responses)
	const first = `{"contents":[{"role":"user","parts":[{"text":"start"}]}`
	_, codec, _ := translated(t, o, first+"]}", false)
	const output = `[{"type":"reasoning","id":"rs_demo","summary":[],"encrypted_content":"private-state"},{"type":"function_call","call_id":"call_1","name":"check","arguments":"{}"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"later"}]}]`
	events := "data: " + `{"type":"response.completed","response":{"id":"reply","status":"completed","output":` + output + `,"usage":{"input_tokens":1,"output_tokens":3,"total_tokens":4}}}` + "\n\n"
	var frames bytes.Buffer
	_, err := codec.Stream(strings.NewReader(events), 1<<20, func(frame []byte) error { _, err := frames.Write(frame); return err }, nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := protocols.WorkflowStreamBody(wire.Gemini, &frames, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	content := value(t, document(t, string(reply)), "/candidates/0/content")
	if value(t, document(t, content.Raw()), "/parts/0/functionCall/id").Raw() != `"call_1"` || strings.Count(content.Raw(), `"functionCall"`) != 1 {
		t.Fatal("tool must precede text exactly once")
	}
	native, _, _ := translated(t, o, first+","+content.Raw()+`,{"role":"user","parts":[{"functionResponse":{"id":"call_1","name":"check","response":{"answer":1}}}]}]}`, false)
	if value(t, native, "/input/1/encrypted_content").Raw() != `"private-state"` {
		t.Fatal("signed tool turn did not survive replay")
	}
}

func TestForeignProviderStateReportsLoss(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Anthropic)
	body := start + `,{"type":"reasoning","encrypted_content":"foreign-state","summary":[]},{"role":"assistant","content":"answer"}` + next
	doc, _, session := translated(t, o, body, false)
	headers := http.Header{}
	session.Headers(headers)
	if headers.Get(reasoning.Header) != "dropped" || strings.Contains(doc.Raw(), "foreign-state") || !strings.Contains(doc.Raw(), "answer") {
		t.Fatalf("foreign history: headers=%v body=%s", headers, doc.Raw())
	}
}

func TestAnthropicParallelToolReplayWithStructuredOutput(t *testing.T) {
	t.Parallel()
	o := owner(wire.Responses, wire.Anthropic)
	const prefix = `{"model":"route","store":false,"max_output_tokens":2048,"reasoning":{"effort":"high"},"text":{"format":{"type":"json_schema","name":"answer","strict":true,"schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}}},"input":[{"role":"user","content":"check both"}`
	_, codec, _ := translated(t, o, prefix+"]}", true)
	const blocks = `[{"type":"thinking","thinking":"plan","signature":"private-sig"},{"type":"tool_use","name":"check","id":"a","input":{"n":1}},{"type":"tool_use","name":"check","id":"b","input":{"n":2}}]`
	reply, err := codec.Project([]byte(`{"id":"m","type":"message","role":"assistant","content":` + blocks + `,"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	output := value(t, document(t, string(reply.Body)), "/output")
	follow := prefix + "," + strings.Trim(output.Raw(), "[]") + `,{"type":"function_call_output","call_id":"b","output":"second"},{"type":"function_call_output","call_id":"a","output":"first"},{"role":"user","content":"summarize"}]}`
	native, _, _ := translated(t, o, follow, true)
	if value(t, native, "/messages/1/content").Raw() != blocks || value(t, native, "/messages").Len() != 3 ||
		value(t, native, "/messages/2/content/0/tool_use_id").Raw() != `"b"` || value(t, native, "/messages/2/content/0/content/0/text").Raw() != `"second"` ||
		value(t, native, "/messages/2/content/1/tool_use_id").Raw() != `"a"` || value(t, native, "/messages/2/content/1/content/0/text").Raw() != `"first"` ||
		value(t, native, "/messages/2/content/2/text").Raw() != `"summarize"` || value(t, native, "/output_config/effort").Raw() != `"high"` ||
		value(t, native, "/output_config/format/schema").Raw() != value(t, document(t, follow), "/text/format/schema").Raw() {
		t.Fatalf("lost history or output controls in %s", native.Raw())
	}
}

func TestAnthropicStreamReplaysThinkingAndToolResults(t *testing.T) {
	t.Parallel()
	o := owner(wire.Anthropic, wire.Responses)
	const start = `{"model":"route","max_tokens":2048,"stream":true,"thinking":{"type":"adaptive"},"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}}},"messages":[{"role":"user","content":"check"}`
	_, codec, _ := translated(t, o, start+"]}", false)
	const items = `[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"private-state"},{"type":"function_call","call_id":"a","name":"check","arguments":"{}"}]`
	source := "data: " + `{"type":"response.completed","response":{"id":"reply","status":"completed","output":` + items + `,"usage":{"input_tokens":8,"output_tokens":5,"output_tokens_details":{"reasoning_tokens":3}}}}` + "\n\n"
	var frames bytes.Buffer
	_, err := codec.Stream(strings.NewReader(source), 1<<20, func(frame []byte) error { _, err := frames.Write(frame); return err }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(frames.Bytes(), []byte("private-state")) || !bytes.Contains(frames.Bytes(), []byte(`"thinking_tokens":3`)) {
		t.Fatalf("invalid thinking projection in %s", frames.String())
	}
	reply, err := protocols.WorkflowStreamBody(wire.Anthropic, &frames, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	content := value(t, document(t, string(reply)), "/content")
	if wire.StringValue(wire.Field(content.Elem(0), "thinking")) != "plan" {
		t.Fatalf("missing summary in %s", reply)
	}
	follow := start + `,{"role":"assistant","content":` + content.Raw() + `},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}]}`
	native, _, _ := translated(t, o, follow, false)
	if value(t, native, "/input/1/encrypted_content").Raw() != `"private-state"` || value(t, native, "/input/2/call_id").Raw() != `"a"` ||
		value(t, native, "/input/3/call_id").Raw() != `"a"` || value(t, native, "/input/3/output").Raw() != `"ok"` ||
		value(t, native, "/text/format/strict").Raw() != "true" || value(t, native, "/reasoning/effort").Raw() != `"high"` {
		t.Fatalf("invalid next turn in %s", native.Raw())
	}
}
