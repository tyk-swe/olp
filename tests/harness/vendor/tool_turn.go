package vendor

import (
	"encoding/json"
	"fmt"
	"strings"
)

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type chatTool struct {
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

func streamTurn(messages []chatMessage, tools []chatTool) ([]byte, string) {
	answer := []byte(`{"role":"assistant","content":"` + Answer + `"}`)
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		return answer, "stop"
	}
	text := string(messages[len(messages)-1].Content)
	if !strings.Contains(text, "fixture read: note.txt") {
		return answer, "stop"
	}
	for _, tool := range tools {
		name := tool.Function.Name
		if name != "Read" && name != "read_file" {
			continue
		}
		calls := []map[string]any{readCall(0, name, "note.txt")}
		if strings.Contains(text, "fixture read: note.txt and missing-note.txt") {
			calls = append(calls, readCall(1, name, "missing-note.txt"))
		}
		delta, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": calls})
		return delta, "tool_calls"
	}
	return answer, "stop"
}

func readCall(index int, name, path string) map[string]any {
	args, _ := json.Marshal(map[string]string{"file_path": path})
	return map[string]any{
		"index": index, "id": fmt.Sprintf("call_fixture_read_%d", index), "type": "function",
		"function": map[string]string{"name": name, "arguments": string(args)},
	}
}
