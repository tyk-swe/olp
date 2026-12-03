package protocols

import (
	"slices"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func currentGeminiTurn(messages []Message) int {
	for i, m := range slices.Backward(messages) {
		if m.Role == "user" && len(m.Parts) != 0 {
			return i
		}
	}
	return 0
}

func sameGeminiStep(current, next Message) bool {
	switch current.Role {
	case "assistant":
		return len(current.Calls) > 0 && next.Role == "assistant" && len(next.Calls) > 0 && len(next.Parts) == 0
	case "tool":
		return len(current.Calls) == 0 && next.Role == "tool" && len(next.Calls) == 0
	default:
		return false
	}
}

func encodeGeminiContents(messages []Message, signatureFrom int) ([]gemContentMsg, []any, error) {
	contents := make([]gemContentMsg, 0, len(messages))
	var pending []any
	system := []any{}
	started := false
	names := map[string]string{}
	for i, m := range messages {
		if m.Name != "" {
			return nil, nil, unsupported("message name")
		}
		continuing := pending != nil
		parts, err := encodeOrderedParts(m, i, wire.Gemini, m.Role == "assistant" && i >= signatureFrom && !continuing)
		if err != nil {
			return nil, nil, err
		}
		if m.Role == "system" || m.Role == "developer" {
			if started {
				return nil, nil, unsupported("late system message")
			}
			system = append(system, parts...)
			continue
		}
		started = true
		role := m.Role
		if role == "assistant" {
			role = "model"
		}
		if role == "tool" {
			if m.ToolID == "" || names[m.ToolID] == "" {
				return nil, nil, unsupported("tool result ID")
			}
			key := "output"
			if m.ToolError {
				key = "error"
			}
			response := gemFnRespPart{FunctionResponse: gemFnRespVal{Name: names[m.ToolID], ID: m.ToolID, Response: map[string]string{key: joinText(m.Parts)}}}
			role = "user"
			parts = []any{response}
		}
		for _, call := range m.Calls {
			names[call.ID] = call.Name
		}
		if continuing {
			pending = append(pending, parts...)
		} else {
			pending = parts
		}
		if i+1 < len(messages) && sameGeminiStep(m, messages[i+1]) {
			continue
		}
		contents = append(contents, gemContentMsg{Role: role, Parts: pending})
		pending = nil
	}
	return contents, system, nil
}
