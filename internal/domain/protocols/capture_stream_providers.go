package protocols

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var (
	smallIndices     = [...]string{"0", "1", "2", "3", "4", "5", "6", "7"}
	smallTextKeys    = [...]string{"0/text", "1/text", "2/text", "3/text", "4/text", "5/text", "6/text", "7/text"}
	smallRefusalKeys = [...]string{"0/refusal", "1/refusal", "2/refusal", "3/refusal", "4/refusal", "5/refusal", "6/refusal", "7/refusal"}
	smallIndexPrefix = [...]string{"0/", "1/", "2/", "3/", "4/", "5/", "6/", "7/"}
)

func captureValueIndex(value oif.Value) (int, string, bool) {
	if value.Kind() != oif.Number {
		return 0, "", false
	}
	raw := value.Raw()
	if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '7' {
		idx := int(raw[0] - '0')
		return idx, smallIndices[idx], true
	}
	idx, err := strconv.Atoi(raw)
	if err != nil || idx < 0 {
		return 0, "", false
	}
	if idx < len(smallIndices) {
		return idx, smallIndices[idx], true
	}
	return idx, strconv.Itoa(idx), true
}

func captureTextKey(idx int, id string) string {
	if idx >= 0 && idx < len(smallTextKeys) {
		return smallTextKeys[idx]
	}
	return id + "/text"
}

func captureRefusalKey(idx int, id string) string {
	if idx >= 0 && idx < len(smallRefusalKeys) {
		return smallRefusalKeys[idx]
	}
	return id + "/refusal"
}

func (s *CaptureStream) completions(root oif.Value) {
	if presentValue(field(root, "error")) {
		s.invalid = true
	}
	choices := field(root, "choices")
	if presentValue(choices) && choices.Kind() != oif.Array {
		s.invalid = true
		return
	}
	for i := range choices.Len() {
		choice := choices.Elem(i)
		idx, id, ok := captureValueIndex(field(choice, "index"))
		if !ok {
			s.invalid = true
			return
		}
		text := s.captureText(field(choice, "text"))
		if s.groups[id] && text != "" {
			s.invalid = true
		}
		if _, exists := s.groups[id]; !exists {
			s.setGroup(id, false)
		}
		if text != "" {
			s.add(captureTextKey(idx, id), text, false, false)
		}
		if reason := s.captureText(field(choice, "finish_reason")); reason != "" {
			if !captureCompleteReason(wire.Completions, reason) {
				s.invalid = true
			}
			s.setGroup(id, true)
			s.done(captureTextKey(idx, id))
		}
	}
}

func (s *CaptureStream) chat(root oif.Value) {
	if presentValue(field(root, "error")) {
		s.invalid = true
	}
	choices := field(root, "choices")
	if presentValue(choices) && choices.Kind() != oif.Array {
		s.invalid = true
		return
	}
	for i := range choices.Len() {
		choice := choices.Elem(i)
		idx, id, ok := captureValueIndex(field(choice, "index"))
		if !ok {
			s.invalid = true
			return
		}
		if _, exists := s.groups[id]; !exists {
			s.setGroup(id, false)
		}
		delta := s.captureObject(field(choice, "delta"))
		if s.output && (presentValue(field(delta, "audio")) || presentValue(field(delta, "images"))) {
			s.invalid = true
		}
		content := s.captureText(field(delta, "content"))
		refusal := s.captureText(field(delta, "refusal"))
		calls := field(delta, "tool_calls")
		if presentValue(calls) && calls.Kind() != oif.Array {
			s.invalid = true
		}
		if s.groups[id] && (content != "" || refusal != "" || calls.Len() > 0) {
			s.invalid = true
		}
		if content != "" {
			s.add(captureTextKey(idx, id), content, false, false)
		}
		if refusal != "" {
			s.add(captureRefusalKey(idx, id), refusal, false, false)
		}
		for j := range calls.Len() {
			call := calls.Elem(j)
			_, callIndex, valid := captureValueIndex(field(call, "index"))
			if !valid {
				s.invalid = true
				continue
			}
			s.chatTool(id+"/"+callIndex, s.captureObject(field(call, "function")))
		}
		if function := s.captureObject(field(delta, "function_call")); function.Kind() == oif.Object {
			s.chatTool(id+"/legacy", function)
		}
		if finish := field(choice, "finish_reason"); presentValue(finish) {
			reason := s.captureText(finish)
			if reason != "stop" && reason != "tool_calls" && reason != "function_call" {
				s.invalid = true
			}
			s.setGroup(id, true)
			prefix := id + "/"
			if idx >= 0 && idx < len(smallIndexPrefix) {
				prefix = smallIndexPrefix[idx]
			}
			for key := range s.calls {
				if strings.HasPrefix(key, prefix) {
					s.done(key)
				}
			}
		}
	}
}

func (s *CaptureStream) chatTool(id string, function oif.Value) {
	s.tool(id, s.captureText(field(function, "name")), s.captureText(field(function, "arguments")), false, false)
}

func (s *CaptureStream) responseItem(item oif.Value, done bool) {
	if item.Kind() != oif.Object {
		s.invalid = true
		return
	}
	id := s.captureText(field(item, "id"))
	if id == "" {
		s.invalid = true
		return
	}
	switch s.captureText(field(item, "type")) {
	case "function_call":
		s.tool(id, s.captureText(field(item, "name")), s.captureText(field(item, "arguments")), true, done)
	case "message":
		if done {
			content := field(item, "content")
			if presentValue(content) && content.Kind() != oif.Array {
				s.invalid = true
				return
			}
			for i := range content.Len() {
				p := s.captureObject(content.Elem(i))
				key := id + "/" + strconv.Itoa(i)
				switch s.captureText(field(p, "type")) {
				case "output_text":
					s.add(key, s.captureText(field(p, "text")), false, true)
				case "refusal":
					s.add(key, s.captureText(field(p, "refusal")), false, true)
				default:
					s.invalid = true
				}
				s.done(key)
			}
		}
	case "reasoning":
	default:
		s.invalid = true
	}
}

func (s *CaptureStream) responses(root oif.Value) {
	typ := s.captureText(field(root, "type"))
	id := s.captureText(field(root, "item_id"))
	switch typ {
	case "response.output_text.delta", "response.refusal.delta":
		_, ix, ok := captureValueIndex(field(root, "content_index"))
		if id == "" || !ok {
			s.invalid = true
			return
		}
		if delta := s.captureText(field(root, "delta")); delta != "" {
			s.add(id+"/"+ix, delta, false, false)
		}
	case "response.output_text.done", "response.refusal.done":
		_, ix, ok := captureValueIndex(field(root, "content_index"))
		if id == "" || !ok {
			s.invalid = true
			return
		}
		value := s.captureText(field(root, "text"))
		if typ == "response.refusal.done" {
			value = s.captureText(field(root, "refusal"))
		}
		key := id + "/" + ix
		s.add(key, value, false, true)
		s.done(key)
	case "response.function_call_arguments.delta":
		if id == "" {
			s.invalid = true
			return
		}
		s.tool(id, "", s.captureText(field(root, "delta")), false, false)
	case "response.function_call_arguments.done":
		if id == "" {
			s.invalid = true
			return
		}
		s.tool(id, "", s.captureText(field(root, "arguments")), true, true)
	case "response.output_item.added":
		s.responseItem(field(root, "item"), false)
	case "response.output_item.done":
		s.responseItem(field(root, "item"), true)
	case "response.completed":
		r := field(root, "response")
		if r.Kind() != oif.Object {
			s.invalid = true
			return
		}
		status, explicit := r.Lookup("status")
		state := s.captureText(status)
		if explicit && (!presentValue(status) || (state != "" && state != "completed")) {
			s.invalid = true
			return
		}
		output := field(r, "output")
		if presentValue(output) && output.Kind() != oif.Array {
			s.invalid = true
			return
		}
		for i := range output.Len() {
			s.responseItem(output.Elem(i), true)
		}
		s.terminal = true
	case "error", "response.failed", "response.incomplete":
		s.invalid = true
	case "response.created", "response.queued", "response.in_progress", "response.content_part.added", "response.content_part.done", "response.output_text.annotation.added", "response.reasoning_summary_part.added", "response.reasoning_summary_part.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done":
	default:
		s.invalid = true
	}
}

func (s *CaptureStream) anthropic(root oif.Value) {
	typ := s.captureText(field(root, "type"))
	_, id, hasID := captureValueIndex(field(root, "index"))
	switch typ {
	case "content_block_start":
		if !hasID {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		b := s.captureObject(field(root, "content_block"))
		switch s.captureText(field(b, "type")) {
		case "text":
			if text := s.captureText(field(b, "text")); text != "" {
				s.add(id, text, false, false)
			}
		case "tool_use":
			args := ""
			if input := field(b, "input"); s.tools && presentValue(input) {
				if input.Kind() != oif.Object {
					s.invalid = true
					return
				}
				if input.Len() != 0 {
					args = input.Raw()
				}
			}
			s.tool(id, s.captureText(field(b, "name")), args, false, false)
		case "thinking", "redacted_thinking":
		default:
			s.invalid = true
		}
	case "content_block_delta":
		if done, ok := s.groups[id]; !ok || done {
			s.invalid = true
			return
		}
		d := s.captureObject(field(root, "delta"))
		switch s.captureText(field(d, "type")) {
		case "text_delta":
			if text := s.captureText(field(d, "text")); text != "" {
				s.add(id, text, false, false)
			}
		case "input_json_delta":
			s.tool(id, "", s.captureText(field(d, "partial_json")), false, false)
		case "thinking_delta", "signature_delta":
		default:
			s.invalid = true
		}
	case "content_block_stop":
		if _, ok := s.groups[id]; !ok {
			s.invalid = true
		}
		s.setGroup(id, true)
		if p := s.calls[id]; p != nil && p.text.Len() == 0 {
			p.text.WriteString("{}")
			s.toolSize += 2
		}
		s.done(id)
	case "message_delta":
		d := field(root, "delta")
		if d.Kind() != oif.Object {
			s.invalid = true
			return
		}
		reason := field(d, "stop_reason")
		if !presentValue(reason) {
			return
		}
		if !captureCompleteReason(wire.Anthropic, s.captureText(reason)) {
			s.invalid = true
			return
		}
		s.anthropicFinished = true
	case "message_stop":
		if !s.anthropicFinished {
			s.invalid = true
			return
		}
		s.terminal = true
	case "message_start", "ping":
	default:
		s.invalid = true
	}
}

func (s *CaptureStream) gemini(root oif.Value) {
	candidates := field(root, "candidates")
	if presentValue(candidates) && candidates.Kind() != oif.Array {
		s.invalid = true
	}
	feedbackVal := field(root, "promptFeedback")
	feedback := s.captureObject(feedbackVal)
	if presentValue(field(root, "error")) || (presentValue(feedbackVal) && (candidates.Len() == 0 || s.captureText(field(feedback, "blockReason")) != "")) {
		s.invalid = true
	}
	for candidateIndex := range candidates.Len() {
		c := s.captureObject(candidates.Elem(candidateIndex))
		idxVal, explicit := c.Lookup("index")
		idx, id, ok := captureValueIndex(idxVal)
		if !explicit {
			idx = candidateIndex
			if candidateIndex < len(smallIndices) {
				id = smallIndices[candidateIndex]
			} else {
				id = strconv.Itoa(candidateIndex)
			}
			ok = true
		}
		if !ok {
			s.invalid = true
			return
		}
		if s.groups[id] {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		content := s.captureObject(field(c, "content"))
		parts := field(content, "parts")
		if presentValue(parts) && parts.Kind() != oif.Array {
			s.invalid = true
		}
		for j := range parts.Len() {
			p := s.captureObject(parts.Elem(j))
			if field(p, "thought").Raw() == "true" {
				continue
			}
			if textVal := field(p, "text"); presentValue(textVal) {
				if text := s.captureText(textVal); text != "" {
					s.add(captureTextKey(idx, id), text, false, false)
				}
			}
			if fnVal := field(p, "functionCall"); presentValue(fnVal) {
				if fnVal.Kind() != oif.Object {
					s.invalid = true
				} else {
					fnID := s.captureText(field(fnVal, "id"))
					key := id + "/id/" + fnID
					if fnID == "" {
						key = fmt.Sprintf("%s/anonymous/%d", id, s.geminiCallSequence)
						s.geminiCallSequence++
					}
					if presentValue(field(fnVal, "partialArgs")) || presentValue(field(fnVal, "willContinue")) {
						s.invalid = true
					}
					args := "{}"
					if a := field(fnVal, "args"); presentValue(a) {
						args = a.Raw()
					}
					s.tool(key, s.captureText(field(fnVal, "name")), args, true, true)
				}
			}
			if s.output && (presentValue(field(p, "inlineData")) || presentValue(field(p, "fileData")) || presentValue(field(p, "executableCode")) || presentValue(field(p, "codeExecutionResult"))) {
				s.invalid = true
			}
		}
		if finish := field(c, "finishReason"); presentValue(finish) {
			if s.captureText(finish) != "STOP" {
				s.invalid = true
			}
			s.setGroup(id, true)
		}
	}
}

func (s *CaptureStream) bedrock(kind string, root oif.Value) {
	_, id, hasID := captureValueIndex(field(root, "contentBlockIndex"))
	switch kind {
	case "contentBlockStart":
		if !hasID {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		start := s.captureObject(field(root, "start"))
		if use := s.captureObject(field(start, "toolUse")); use.Kind() == oif.Object {
			s.tool(id, s.captureText(field(use, "name")), "", false, false)
		}
	case "contentBlockDelta":
		if !hasID || s.groups[id] {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		d := s.captureObject(field(root, "delta"))
		textVal := field(d, "text")
		if presentValue(textVal) {
			if text := s.captureText(textVal); text != "" {
				s.add(id, text, false, false)
			}
		}
		toolVal := field(d, "toolUse")
		if presentValue(toolVal) {
			if toolVal.Kind() != oif.Object {
				s.invalid = true
			} else {
				s.tool(id, "", s.captureText(field(toolVal, "input")), false, false)
			}
		}
		if !presentValue(textVal) && !presentValue(toolVal) && !presentValue(field(d, "reasoningContent")) {
			s.invalid = true
		}
	case "contentBlockStop":
		if _, ok := s.groups[id]; !ok {
			s.invalid = true
		}
		s.setGroup(id, true)
		s.done(id)
	case "messageStop":
		reason := s.captureText(field(root, "stopReason"))
		if reason != "end_turn" && reason != "tool_use" && reason != "stop_sequence" {
			s.invalid = true
		}
		s.terminal = true
	case "messageStart", "metadata":
	default:
		s.invalid = true
	}
}
