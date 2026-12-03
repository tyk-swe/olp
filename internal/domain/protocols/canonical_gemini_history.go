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

func encodeGeminiContents(messages []Message, signatureFrom int) ([]gemContentMsg, []any, error) {
	type geminiTurn struct {
		role  string
		parts []any
		tool  bool
		calls bool
	}
	turns := make([]geminiTurn, 0, len(messages))
	system := []any{}
	started := false
	names := map[string]string{}
	for i, m := range messages {
		if m.Name != "" {
			return nil, nil, unsupported("message name")
		}
		parts, err := encodeParts(m, i, wire.Gemini)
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
			if len(m.Calls) == 0 && len(turns) > 0 && turns[len(turns)-1].tool {
				last := &turns[len(turns)-1]
				last.parts = append(last.parts, response)
				continue
			}
			role = "user"
			parts = []any{response}
		}
		for _, call := range m.Calls {
			names[call.ID] = call.Name
		}
		continuing := role == "model" && len(m.Parts) == 0 && len(m.Calls) != 0 && len(turns) != 0 && turns[len(turns)-1].calls
		if continuing {
			last := &turns[len(turns)-1]
			last.parts = append(last.parts, parts...)
			continue
		}
		if role == "model" && len(m.Calls) > 0 && i >= signatureFrom {
			for j, block := range parts {
				if call, ok := block.(gemFnCallPart); ok {
					// Required sentinel and placement contract:
					// https://ai.google.dev/gemini-api/docs/thought-signatures?generate-content=true, verified 2026-12-02.
					call.ThoughtSignature = "skip_thought_signature_validator"
					parts[j] = call
					break
				}
			}
		}
		turns = append(turns, geminiTurn{role: role, parts: parts, tool: m.Role == "tool" && len(m.Calls) == 0, calls: role == "model" && len(m.Calls) > 0})
	}
	contents := make([]gemContentMsg, len(turns))
	for i, t := range turns {
		contents[i] = gemContentMsg{Parts: t.parts, Role: t.role}
	}
	return contents, system, nil
}
