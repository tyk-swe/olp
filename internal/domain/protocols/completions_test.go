package protocols

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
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

func TestLegacyCompletionRejectsMalformedLogprobs(t *testing.T) {
	for _, value := range []string{"-1", "true"} {
		if _, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":"hello","logprobs":`+value+`}`), ""); err == nil {
			t.Fatalf("accepted logprobs %s", value)
		}
	}
	if _, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":"hello","logprobs":6}`), ""); err != nil {
		t.Fatalf("rejected non-negative logprobs 6: %v", err)
	}
}

func TestLegacyCompletionCannotIntroduceRetainedState(t *testing.T) {
	for _, name := range []string{"background", "conversation", "previous_response_id", "input_file_id", "file_id"} {
		if _, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":"hello","`+name+`":true}`), ""); err == nil {
			t.Fatalf("accepted retained field %s", name)
		}
	}
}

func TestLegacyCompletionMappingHonorsVendorContract(t *testing.T) {
	for _, tc := range []struct {
		vendor, field, value string
	}{
		{"deepseek", "presence_penalty", "0.5"},
		{"together", "logit_bias", `{"1":1}`},
		{"cohere", "n", "2"},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			for _, useDefault := range []bool{false, true} {
				body := `{"model":"route","prompt":"hello"`
				var defaults Object
				if useDefault {
					defaults = Object{tc.field: json.RawMessage(tc.value)}
				} else {
					body += `,"` + tc.field + `":` + tc.value
				}
				r, err := Parse(wire.Completions, []byte(body+`}`), "")
				if err != nil {
					t.Fatal(err)
				}
				encoded, _, err := EncodeTarget(r, wire.Chat, "openai_compatible", tc.vendor, "upstream", defaults)
				_, shape, _ := vendors.Shape(tc.vendor, "generation")
				if slices.Contains(shape.Unsupported, tc.field) {
					if refusal, ok := errors.AsType[*wire.RequestError](err); !ok || refusal.Param != tc.field {
						t.Fatalf("expected unsupported %s (default=%v): %s, %v", tc.field, useDefault, encoded, err)
					}
					continue
				}
				if err != nil || string(jsonPath(t, encoded, tc.field)) != tc.value {
					t.Fatalf("encode %s (default=%v): %s, %v", tc.field, useDefault, encoded, err)
				}
			}
		})
	}
	r, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":"hello","seed":7}`), "")
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := EncodeTarget(r, wire.Chat, "openai_compatible", "mistral", "upstream", nil)
	if err != nil {
		t.Fatal(err)
	}
	var fields Object
	if err := json.Unmarshal(body, &fields); err != nil || string(fields["random_seed"]) != "7" || fields["seed"] != nil {
		t.Fatalf("seed rewrite: %s (%v)", body, err)
	}
}

func TestLegacyCompletionMappingPreservesDefaultLimit(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		defaults     Object
		want         string
	}{
		{name: "omitted", want: "16"},
		{name: "null", fields: `,"max_tokens":null`, want: "16"},
		{name: "explicit defaults", fields: `,"echo":false,"best_of":1,"suffix":null,"logprobs":null,"max_tokens":30`, want: "30"},
		{name: "decimal best_of", fields: `,"best_of":1.0`, want: "16"},
		{name: "exponent n overrides provider", fields: `,"best_of":1,"n":1e0`, defaults: Object{"n": raw(2)}, want: "16"},
		{name: "explicit", fields: `,"max_tokens":50`, want: "50"},
		{name: "provider", defaults: Object{"max_tokens": raw(32)}, want: "32"},
		{name: "null overrides provider", fields: `,"max_tokens":null`, defaults: Object{"max_tokens": raw(32)}, want: "16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":"hello"`+tc.fields+`}`), "")
			if err != nil {
				t.Fatal(err)
			}
			body, _, err := EncodeTarget(r, wire.Chat, "openai", "openai", "upstream", tc.defaults)
			if err != nil {
				t.Fatal(err)
			}
			var fields Object
			if err := json.Unmarshal(body, &fields); err != nil || string(fields["max_tokens"]) != tc.want {
				t.Fatalf("output bound: %s (%v)", body, err)
			}
			for _, key := range []string{"echo", "best_of", "logprobs", "suffix"} {
				if _, ok := fields[key]; ok {
					t.Errorf("legacy option %s reached Chat: %s", key, body)
				}
			}
		})
	}
}

func TestLegacyCompletionPreservesCacheWriteUsage(t *testing.T) {
	usage := `"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10,"prompt_tokens_details":{"cached_tokens":2,"cache_write_tokens":3}}`
	for _, family := range []wire.Format{wire.Completions, wire.Chat} {
		choice := `{"index":0,"text":"hello","finish_reason":"stop"}`
		object := "text_completion"
		if family == wire.Chat {
			choice = `{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}`
			object = "chat.completion"
		}
		body := `{"object":"` + object + `","model":"upstream","choices":[` + choice + `],` + usage + `}`
		result, err := Decode(family, wire.Completions, []byte(body), "route", "")
		if err != nil || result.Usage.CacheWriteInputTokens == nil || *result.Usage.CacheWriteInputTokens != 3 {
			t.Fatalf("unary %s cache write usage: %+v %v", family, result, err)
		}
		chunk := strings.ReplaceAll(strings.ReplaceAll(choice, `"message"`, `"delta"`), `"role":"assistant",`, "")
		frame := `data: {"object":"text_completion","model":"upstream","choices":[` + chunk + `],` + usage + `}` + "\n\ndata: [DONE]\n\n"
		if family == wire.Chat {
			frame = strings.Replace(frame, `"object":"text_completion"`, `"object":"chat.completion.chunk"`, 1)
		}
		result, err = Stream(family, wire.Completions, strings.NewReader(frame), 4096, "route", func([]byte) error { return nil })
		if err != nil || result.Usage.CacheWriteInputTokens == nil || *result.Usage.CacheWriteInputTokens != 3 {
			t.Fatalf("stream %s cache write usage: %+v %v", family, result, err)
		}
		for _, invalid := range []string{"-1", `"three"`} {
			bad := strings.Replace(body, `"cache_write_tokens":3`, `"cache_write_tokens":`+invalid, 1)
			if _, err := Decode(family, wire.Completions, []byte(bad), "route", ""); err == nil {
				t.Fatalf("accepted cache write count %s", invalid)
			}
		}
		clamped := strings.Replace(body, `"cache_write_tokens":3`, `"cache_write_tokens":9`, 1)
		if res, err := Decode(family, wire.Completions, []byte(clamped), "route", ""); err != nil || res.Usage.CacheWriteInputTokens == nil || *res.Usage.CacheWriteInputTokens != 6 {
			t.Fatalf("clamped cache write = %+v err=%v, want 6", res, err)
		}
	}
}

func TestLegacyCompletionRejectsInconsistentUsageEverywhere(t *testing.T) {
	for _, family := range []wire.Format{wire.Completions, wire.Chat} {
		for _, usage := range []string{
			`{"prompt_tokens":9223372036854775807,"completion_tokens":1}`,
		} {
			choice := `{"index":0,"text":"hello","finish_reason":"stop"}`
			object := "text_completion"
			if family == wire.Chat {
				choice = `{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}`
				object = "chat.completion"
			}
			body := `{"object":"` + object + `","model":"upstream","choices":[` + choice + `],"usage":` + usage + `}`
			if _, err := Decode(family, wire.Completions, []byte(body), "route", ""); err == nil {
				t.Fatalf("unary %s accepted %s", family, usage)
			}
			chunk := strings.ReplaceAll(strings.ReplaceAll(choice, `"message"`, `"delta"`), `"role":"assistant",`, "")
			if family == wire.Chat {
				object = "chat.completion.chunk"
			}
			stream := `data: {"object":"` + object + `","model":"upstream","choices":[` + chunk + `],"usage":` + usage + `}` + "\n\ndata: [DONE]\n\n"
			result, err := Stream(family, wire.Completions, strings.NewReader(stream), 4096, "route", func([]byte) error { return nil })
			if err == nil || result != nil && result.UsageComplete {
				t.Fatalf("stream %s accepted complete usage %s", family, usage)
			}
		}
	}
}

func TestCompletionUsageContractDoesNotConstrainNativeChat(t *testing.T) {
	usage := `"usage":{"prompt_tokens":32,"completion_tokens":9,"total_tokens":135}`
	body := `{"id":"c","object":"chat.completion","model":"upstream","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],` + usage + `}`
	c, err := Decode(wire.Chat, wire.Chat, []byte(body), "route", "")
	if err != nil || c.Usage.TotalTokens != 135 {
		t.Fatalf("native vendor total changed: %+v %v", c, err)
	}
	stream := `data: {"object":"chat.completion.chunk","model":"upstream","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}],` + usage + `}` + "\n\ndata: [DONE]\n\n"
	c, err = Stream(wire.Chat, wire.Chat, strings.NewReader(stream), 4096, "route", func([]byte) error { return nil })
	if err != nil || c.Usage.TotalTokens != 135 {
		t.Fatalf("native vendor stream total changed: %+v %v", c, err)
	}
}
