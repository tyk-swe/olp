package protocols

import (
	"cmp"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var completionChatFields = strings.Fields("model prompt max_tokens temperature top_p n stop stream stream_options presence_penalty frequency_penalty logit_bias user seed")

func encodeCompletionChat(r *wire.Request, target wire.Format, kind, vendor, model string, defaults Object, applied *[]oif.Provenance) (string, wire.Format, error) {
	if target != wire.Chat {
		return "", target, unsupported("completions_mapping")
	}
	f := r.Document()
	var prompt string
	if json.Unmarshal(f["prompt"], &prompt) != nil {
		return "", target, unsupported("prompt")
	}
	isOne := func(value string) bool {
		n, ok := wire.ParseCount(value)
		return ok && n == 1
	}
	n := cmp.Or(string(f["n"]), strings.TrimSpace(string(defaults["n"])), "1")
	if isOne(string(f["best_of"])) && (n == "null" || isOne(n)) {
		delete(f, "best_of")
	}
	if string(f["echo"]) == "false" {
		delete(f, "echo")
	}
	for _, key := range []string{"echo", "best_of", "suffix", "logprobs"} {
		if !present(f[key]) {
			delete(f, key)
		}
	}
	for key := range f {
		if !slices.Contains(completionChatFields, key) {
			return "", target, unsupported(key)
		}
	}
	for key := range defaults {
		if !slices.Contains(completionChatFields, key) || key == "model" || key == "prompt" || key == "stream" {
			return "", target, unsupported("defaults/" + key)
		}
	}
	if options, err := optionalObject(f["stream_options"]); err != nil {
		return "", target, unsupported("stream_options")
	} else {
		for name := range options {
			if name != "include_usage" && name != "include_obfuscation" {
				return "", target, unsupported("stream_options/" + name)
			}
		}
	}
	delete(f, "prompt")
	// Legacy Completions defaults to 16 output tokens. An omitted or null
	// Chat limit would instead allow the remaining model context.
	if limit, explicit := f["max_tokens"]; explicit && !present(limit) || !explicit && !present(defaults["max_tokens"]) {
		f["max_tokens"] = raw(16)
	}
	f["messages"] = raw([]any{map[string]any{"role": "user", "content": prompt}})
	f["model"] = raw(r.Route)
	parsed, err := openai.Parse(wire.Chat, raw(f))
	if err != nil {
		return "", target, err
	}
	return encodeTransformed(parsed, target, kind, vendor, model, defaults, applied, false, ReasoningPolicy{})
}

// Project every candidate in place. A refusal or tool result has no text-
// completion equivalent and fails rather than being silently discarded.
func projectChatCompletion(body []byte, streaming bool) ([]byte, error) {
	f, err := object(body)
	if err != nil {
		return nil, err
	}
	choices := arr(f["choices"])
	for i, v := range choices {
		c, e := object(v)
		if e != nil {
			return nil, e
		}
		name := "message"
		if streaming {
			name = "delta"
		}
		m, e := object(c[name])
		if e != nil {
			if streaming && !present(c[name]) {
				m = Object{}
			} else {
				return nil, protocolError("chat completion omitted " + name)
			}
		}
		if present(m["refusal"]) && str(m["refusal"]) != "" {
			return nil, protocolError("chat refusal has no legacy completion mapping")
		}
		if present(m["tool_calls"]) && len(arr(m["tool_calls"])) > 0 {
			return nil, protocolError("chat tool_calls has no legacy completion mapping")
		}
		text := ""
		if present(m["content"]) {
			if json.Unmarshal(m["content"], &text) != nil {
				return nil, protocolError("chat content is not text")
			}
		}
		outChoice := Object{
			"index":         c["index"],
			"text":          raw(text),
			"logprobs":      raw(nil),
			"finish_reason": c["finish_reason"],
		}
		if _, hasFinish := c["finish_reason"]; !hasFinish {
			outChoice["finish_reason"] = raw(nil)
		}
		choices[i] = raw(outChoice)
	}
	out := Object{
		"object":  raw("text_completion"),
		"choices": raw(choices),
	}
	for _, key := range []string{"id", "created", "model", "usage", "system_fingerprint", "service_tier"} {
		if v, ok := f[key]; ok {
			out[key] = v
		}
	}
	if streaming {
		if v, ok := f["obfuscation"]; ok {
			out["obfuscation"] = v
		}
	}
	return raw(out), nil
}

func streamCompletionChat(r io.Reader, maxEvent int, route string, includeUsage bool, emit wire.Emit, observe func(oif.Event) error, expected int64) (*wire.Completion, error) {
	return openai.StreamMetadataEvents(wire.Chat, wire.Completions, r, maxEvent, route, includeUsage, func(frame []byte) error {
		return sse.Decode(strings.NewReader(string(frame)), max(len(frame), maxEvent), func(f sse.Frame) error {
			if f.Data == "[DONE]" {
				return emit(f.Encode())
			}
			projected, err := projectChatCompletion([]byte(f.Data), true)
			if err != nil {
				return err
			}
			f.Data = string(projected)
			return emit(f.Encode())
		})
	}, observe, expected)
}
