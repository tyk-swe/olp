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
	if wire.Present(wire.Field(root, "error")) {
		s.invalid = true
	}
	choices := wire.Field(root, "choices")
	if wire.Present(choices) && choices.Kind() != oif.Array {
		s.invalid = true
		return
	}
	for i := range choices.Len() {
		choice := choices.Elem(i)
		idx, id, ok := captureValueIndex(wire.Field(choice, "index"))
		if !ok {
			s.invalid = true
			return
		}
		text := s.captureText(wire.Field(choice, "text"))
		if s.groups[id] && text != "" {
			s.invalid = true
		}
		if _, exists := s.groups[id]; !exists {
			s.setGroup(id, false)
		}
		if text != "" {
			s.add(captureTextKey(idx, id), text, false, false)
		}
		if reason := s.captureText(wire.Field(choice, "finish_reason")); reason != "" {
			if !captureCompleteReason(wire.Completions, reason) {
				s.invalid = true
			}
			s.setGroup(id, true)
			s.done(captureTextKey(idx, id))
		}
	}
}

func (s *CaptureStream) chat(root oif.Value) {
	var choices oif.Value
	for i := range root.Len() {
		m := root.MemberAt(i)
		switch m.Name {
		case "error":
			if wire.Present(m.Value) {
				s.invalid = true
			}
		case "choices":
			choices = m.Value
		}
	}
	if wire.Present(choices) && choices.Kind() != oif.Array {
		s.invalid = true
		return
	}
	for i := range choices.Len() {
		choice := choices.Elem(i)
		var indexVal, deltaVal, finishVal oif.Value
		for j := range choice.Len() {
			m := choice.MemberAt(j)
			switch m.Name {
			case "index":
				indexVal = m.Value
			case "delta":
				deltaVal = m.Value
			case "finish_reason":
				finishVal = m.Value
			}
		}
		idx, id, ok := captureValueIndex(indexVal)
		if !ok {
			s.invalid = true
			return
		}
		var groupDone bool
		if idx >= 0 && idx < len(s.smallGroups) {
			state := s.smallGroups[idx]
			if state == 0 {
				s.setGroup(id, false)
				s.smallGroups[idx] = 1
			} else {
				groupDone = state == 2
			}
		} else {
			done, exists := s.groups[id]
			if !exists {
				s.setGroup(id, false)
			}
			groupDone = done
		}
		delta := s.captureObject(deltaVal)
		var contentVal, refusalVal, calls, functionVal oif.Value
		for j := range delta.Len() {
			m := delta.MemberAt(j)
			switch m.Name {
			case "audio", "images":
				if s.output && wire.Present(m.Value) {
					s.invalid = true
				}
			case "content":
				contentVal = m.Value
			case "refusal":
				refusalVal = m.Value
			case "tool_calls":
				calls = m.Value
			case "function_call":
				functionVal = m.Value
			}
		}
		content := s.captureText(contentVal)
		refusal := s.captureText(refusalVal)
		if wire.Present(calls) && calls.Kind() != oif.Array {
			s.invalid = true
		}
		if groupDone && (content != "" || refusal != "" || calls.Len() > 0) {
			s.invalid = true
		}
		if content != "" {
			s.addSmallText(idx, id, content)
		}
		if refusal != "" {
			s.add(captureRefusalKey(idx, id), refusal, false, false)
		}
		for j := range calls.Len() {
			call := calls.Elem(j)
			_, callIndex, valid := captureValueIndex(wire.Field(call, "index"))
			if !valid {
				s.invalid = true
				continue
			}
			s.chatTool(id+"/"+callIndex, s.captureObject(wire.Field(call, "function")))
		}
		if function := s.captureObject(functionVal); function.Kind() == oif.Object {
			s.chatTool(id+"/legacy", function)
		}
		if wire.Present(finishVal) {
			reason := s.captureText(finishVal)
			if reason != "stop" && reason != "tool_calls" && reason != "function_call" {
				s.invalid = true
			}
			s.setGroup(id, true)
			if idx >= 0 && idx < len(s.smallGroups) {
				s.smallGroups[idx] = 2
			}
			if len(s.calls) > 0 {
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
}

func (s *CaptureStream) chatTool(id string, function oif.Value) {
	s.tool(id, s.captureText(wire.Field(function, "name")), s.captureText(wire.Field(function, "arguments")), false, false)
}

func (s *CaptureStream) responseItem(item oif.Value, done bool) {
	if item.Kind() != oif.Object {
		s.invalid = true
		return
	}
	id := s.captureText(wire.Field(item, "id"))
	if id == "" {
		s.invalid = true
		return
	}
	switch s.captureText(wire.Field(item, "type")) {
	case "function_call":
		s.tool(id, s.captureText(wire.Field(item, "name")), s.captureText(wire.Field(item, "arguments")), true, done)
	case "message":
		if done {
			content := wire.Field(item, "content")
			if wire.Present(content) && content.Kind() != oif.Array {
				s.invalid = true
				return
			}
			for i := range content.Len() {
				p := s.captureObject(content.Elem(i))
				key := id + "/" + strconv.Itoa(i)
				switch s.captureText(wire.Field(p, "type")) {
				case "output_text":
					s.add(key, s.captureText(wire.Field(p, "text")), false, true)
				case "refusal":
					s.add(key, s.captureText(wire.Field(p, "refusal")), false, true)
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
	typ := s.captureText(wire.Field(root, "type"))
	id := s.captureText(wire.Field(root, "item_id"))
	switch typ {
	case "response.output_text.delta", "response.refusal.delta":
		_, ix, ok := captureValueIndex(wire.Field(root, "content_index"))
		if id == "" || !ok {
			s.invalid = true
			return
		}
		if delta := s.captureText(wire.Field(root, "delta")); delta != "" {
			s.add(id+"/"+ix, delta, false, false)
		}
	case "response.output_text.done", "response.refusal.done":
		_, ix, ok := captureValueIndex(wire.Field(root, "content_index"))
		if id == "" || !ok {
			s.invalid = true
			return
		}
		value := s.captureText(wire.Field(root, "text"))
		if typ == "response.refusal.done" {
			value = s.captureText(wire.Field(root, "refusal"))
		}
		key := id + "/" + ix
		s.add(key, value, false, true)
		s.done(key)
	case "response.function_call_arguments.delta":
		if id == "" {
			s.invalid = true
			return
		}
		s.tool(id, "", s.captureText(wire.Field(root, "delta")), false, false)
	case "response.function_call_arguments.done":
		if id == "" {
			s.invalid = true
			return
		}
		s.tool(id, "", s.captureText(wire.Field(root, "arguments")), true, true)
	case "response.output_item.added":
		s.responseItem(wire.Field(root, "item"), false)
	case "response.output_item.done":
		s.responseItem(wire.Field(root, "item"), true)
	case "response.completed":
		r := wire.Field(root, "response")
		if r.Kind() != oif.Object {
			s.invalid = true
			return
		}
		status, explicit := r.Lookup("status")
		state := s.captureText(status)
		if explicit && (!wire.Present(status) || (state != "" && state != "completed")) {
			s.invalid = true
			return
		}
		output := wire.Field(r, "output")
		if wire.Present(output) && output.Kind() != oif.Array {
			s.invalid = true
			return
		}
		for i := range output.Len() {
			s.responseItem(output.Elem(i), true)
		}
		s.terminal = true
	case "error", "response.failed", "response.incomplete":
		s.invalid = true
	case "response.created", "response.queued", "response.in_progress", "response.content_part.added", "response.content_part.done", "response.output_text.annotation.added", "response.reasoning_summary_part.added", "response.reasoning_summary_part.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_text.delta", "response.reasoning_text.done":
	default:
		s.invalid = true
	}
}

func (s *CaptureStream) anthropic(root oif.Value) {
	typ := s.captureText(wire.Field(root, "type"))
	_, id, hasID := captureValueIndex(wire.Field(root, "index"))
	switch typ {
	case "content_block_start":
		if !hasID {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		b := s.captureObject(wire.Field(root, "content_block"))
		switch s.captureText(wire.Field(b, "type")) {
		case "text":
			if text := s.captureText(wire.Field(b, "text")); text != "" {
				s.add(id, text, false, false)
			}
		case "tool_use":
			args := ""
			if input := wire.Field(b, "input"); s.tools && wire.Present(input) {
				if input.Kind() != oif.Object {
					s.invalid = true
					return
				}
				if input.Len() != 0 {
					args = input.Raw()
				}
			}
			s.tool(id, s.captureText(wire.Field(b, "name")), args, false, false)
		case "thinking", "redacted_thinking":
		default:
			s.invalid = true
		}
	case "content_block_delta":
		if done, ok := s.groups[id]; !ok || done {
			s.invalid = true
			return
		}
		d := s.captureObject(wire.Field(root, "delta"))
		switch s.captureText(wire.Field(d, "type")) {
		case "text_delta":
			if text := s.captureText(wire.Field(d, "text")); text != "" {
				s.add(id, text, false, false)
			}
		case "input_json_delta":
			s.tool(id, "", s.captureText(wire.Field(d, "partial_json")), false, false)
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
		d := wire.Field(root, "delta")
		if d.Kind() != oif.Object {
			s.invalid = true
			return
		}
		reason := wire.Field(d, "stop_reason")
		if !wire.Present(reason) {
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
	candidates := wire.Field(root, "candidates")
	if wire.Present(candidates) && candidates.Kind() != oif.Array {
		s.invalid = true
	}
	feedbackVal := wire.Field(root, "promptFeedback")
	feedback := s.captureObject(feedbackVal)
	if wire.Present(wire.Field(root, "error")) || (wire.Present(feedbackVal) && (candidates.Len() == 0 || s.captureText(wire.Field(feedback, "blockReason")) != "")) {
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
		content := s.captureObject(wire.Field(c, "content"))
		parts := wire.Field(content, "parts")
		if wire.Present(parts) && parts.Kind() != oif.Array {
			s.invalid = true
		}
		for j := range parts.Len() {
			p := s.captureObject(parts.Elem(j))
			if wire.Field(p, "thought").Raw() == "true" {
				continue
			}
			if textVal := wire.Field(p, "text"); wire.Present(textVal) {
				if text := s.captureText(textVal); text != "" {
					s.add(captureTextKey(idx, id), text, false, false)
				}
			}
			if fnVal := wire.Field(p, "functionCall"); wire.Present(fnVal) {
				if fnVal.Kind() != oif.Object {
					s.invalid = true
				} else {
					fnID := s.captureText(wire.Field(fnVal, "id"))
					key := id + "/id/" + fnID
					if fnID == "" {
						key = fmt.Sprintf("%s/anonymous/%d", id, s.geminiCallSequence)
						s.geminiCallSequence++
					}
					if wire.Present(wire.Field(fnVal, "partialArgs")) || wire.Present(wire.Field(fnVal, "willContinue")) {
						s.invalid = true
					}
					args := "{}"
					if a := wire.Field(fnVal, "args"); wire.Present(a) {
						args = a.Raw()
					}
					s.tool(key, s.captureText(wire.Field(fnVal, "name")), args, true, true)
				}
			}
			if s.output && (wire.Present(wire.Field(p, "inlineData")) || wire.Present(wire.Field(p, "fileData")) || wire.Present(wire.Field(p, "executableCode")) || wire.Present(wire.Field(p, "codeExecutionResult"))) {
				s.invalid = true
			}
		}
		if finish := wire.Field(c, "finishReason"); wire.Present(finish) {
			if s.captureText(finish) != "STOP" {
				s.invalid = true
			}
			s.setGroup(id, true)
		}
	}
}

func (s *CaptureStream) bedrock(kind string, root oif.Value) {
	_, id, hasID := captureValueIndex(wire.Field(root, "contentBlockIndex"))
	switch kind {
	case "contentBlockStart":
		if !hasID {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		start := s.captureObject(wire.Field(root, "start"))
		if use := s.captureObject(wire.Field(start, "toolUse")); use.Kind() == oif.Object {
			s.tool(id, s.captureText(wire.Field(use, "name")), "", false, false)
		}
	case "contentBlockDelta":
		if !hasID || s.groups[id] {
			s.invalid = true
			return
		}
		s.setGroup(id, false)
		d := s.captureObject(wire.Field(root, "delta"))
		textVal := wire.Field(d, "text")
		if wire.Present(textVal) {
			if text := s.captureText(textVal); text != "" {
				s.add(id, text, false, false)
			}
		}
		toolVal := wire.Field(d, "toolUse")
		if wire.Present(toolVal) {
			if toolVal.Kind() != oif.Object {
				s.invalid = true
			} else {
				s.tool(id, "", s.captureText(wire.Field(toolVal, "input")), false, false)
			}
		}
		if !wire.Present(textVal) && !wire.Present(toolVal) && !wire.Present(wire.Field(d, "reasoningContent")) {
			s.invalid = true
		}
	case "contentBlockStop":
		if _, ok := s.groups[id]; !ok {
			s.invalid = true
		}
		s.setGroup(id, true)
		s.done(id)
	case "messageStop":
		reason := s.captureText(wire.Field(root, "stopReason"))
		if reason != "end_turn" && reason != "tool_use" && reason != "stop_sequence" {
			s.invalid = true
		}
		s.terminal = true
	case "messageStart", "metadata":
	default:
		s.invalid = true
	}
}
