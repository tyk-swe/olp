package protocols

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestLegacyCompletionsMapping(t *testing.T) {
	r, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":["hello"],"store":true,"top_k":7,"max_tokens":8,"n":2}`), "")
	if err != nil {
		t.Fatal(err)
	}
	body, family, err := EncodeTarget(r, wire.Chat, "openai", "openai", "upstream", nil)
	if err != nil || family != wire.Chat || !strings.Contains(string(body), `"top_k":7`) || !strings.Contains(string(body), `"store":true`) || !strings.Contains(string(body), `"content":"hello"`) || strings.Contains(string(body), `"prompt"`) {
		t.Fatalf("mapping: %s %s %v", body, family, err)
	}
	input := `{"id":"cmpl-1","object":"chat.completion","model":"upstream","created":1,"choices":[{"index":0,"message":{"role":"assistant","content":"one"},"finish_reason":"stop"},{"index":1,"message":{"role":"assistant","content":"two"},"finish_reason":"length"}],"usage":{"prompt_tokens":2,"completion_tokens":4,"total_tokens":6}}`
	c, err := Decode(wire.Chat, wire.Completions, []byte(input), "route", "")
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Choices []struct {
			Text  string
			Index int
		}
	}
	if json.Unmarshal(c.Body, &result) != nil || len(result.Choices) != 2 || result.Choices[1].Text != "two" || c.Usage.TotalTokens != 6 {
		t.Fatalf("result: %s %+v", c.Body, c.Usage)
	}
	for _, extra := range []string{`"prompt":["a","b"]`, `"prompt":"hello","echo":true`, `"prompt":"hello","best_of":2`, `"prompt":"hello","n":2,"best_of":1`, `"prompt":"hello","logprobs":0`, `"prompt":"hello","suffix":"x"`} {
		fields := `{"model":"route",` + extra + `}`
		r, err := Parse(wire.Completions, []byte(fields), "")
		if err == nil {
			_, _, err = EncodeTarget(r, wire.Chat, "openai", "openai", "upstream", nil)
		}
		if err == nil {
			t.Errorf("accepted unmappable %s", extra)
		}
	}
	r, _ = Parse(wire.Completions, []byte(`{"model":"route","prompt":"hi"}`), "")
	if _, _, err = EncodeTarget(r, wire.Chat, "openai", "openai", "upstream", Object{"prompt": raw("override")}); err == nil {
		t.Fatal("unmapped target default admitted")
	}
}

func TestLegacyCompletionsNativeAndStream(t *testing.T) {
	r, err := Parse(wire.Completions, []byte(`{ "model":"route", "prompt":[1,2],"echo":true,"extension":{"v":1.00}}`), "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := PrepareIdentity(r, "upstream")
	if err != nil || !strings.Contains(string(p.Document().Bytes()), `"v":1.00`) {
		t.Fatalf("native: %s %v", p.Document().Bytes(), err)
	}
	body := `{ "id":"c", "object":"text_completion", "model":"upstream", "choices":[{"index":0,"text":"hello","finish_reason":"stop","logprobs":null}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3},"extension":1.00 }`
	c, err := Decode(wire.Completions, wire.Completions, []byte(body), "route", "")
	if err != nil || c.OutputText != "hello" || !strings.Contains(string(c.Body), `"extension":1.00`) {
		t.Fatalf("native result: %+v %v", c, err)
	}
	native := `data: {"object":"text_completion","model":"upstream","choices":[{"index":0,"text":"hello","finish_reason":"stop"}]}` + "\n\n" + `data: {"object":"text_completion","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}` + "\n\ndata: [DONE]\n\n"
	chat := strings.ReplaceAll(strings.ReplaceAll(native, `"object":"text_completion"`, `"object":"chat.completion.chunk"`), `"text":"hello"`, `"delta":{"content":"hello"}`)
	for _, tc := range []struct {
		source wire.Format
		input  string
	}{{wire.Completions, native}, {wire.Chat, chat}, {wire.Chat, strings.Replace(chat, `"index":0,`, "", 1)}} {
		var out strings.Builder
		c, err = Stream(tc.source, wire.Completions, strings.NewReader(tc.input), 4096, "route", func(b []byte) error { out.Write(b); return nil })
		if err != nil || c.Usage == nil || c.Usage.TotalTokens != 3 || !strings.Contains(out.String(), `"index":0`) || !strings.Contains(out.String(), `"text":"hello"`) || !strings.Contains(out.String(), "[DONE]") {
			t.Fatalf("stream %s: %s %+v %v", tc.source, out.String(), c, err)
		}
		noDone := strings.ReplaceAll(tc.input, "data: [DONE]\n\n", "")
		if _, err = Stream(tc.source, wire.Completions, strings.NewReader(noDone), 4096, "route", func([]byte) error { return nil }); err != nil {
			t.Fatalf("finished stream without [DONE] rejected: %v", err)
		}
		unfinished := strings.ReplaceAll(noDone, `"finish_reason":"stop"`, `"finish_reason":null`)
		if _, err = Stream(tc.source, wire.Completions, strings.NewReader(unfinished), 4096, "route", func([]byte) error { return nil }); err == nil {
			t.Fatal("truncated stream accepted")
		}
	}
}
