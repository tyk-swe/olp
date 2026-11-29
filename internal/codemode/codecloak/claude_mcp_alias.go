package codecloak

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

//go:embed bip39_words.txt
var bip39WordsRaw string

var bip39Words = func() []string {
	lines := strings.Split(strings.TrimSpace(bip39WordsRaw), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if w := strings.TrimSpace(line); w != "" {
			out = append(out, w)
		}
	}
	return out
}()

var claudeBuiltinTools = map[string]bool{
	"Agent": true, "AskUserQuestion": true, "Bash": true, "CronCreate": true,
	"CronDelete": true, "CronList": true, "Edit": true, "EnterPlanMode": true,
	"EnterWorktree": true, "ExitPlanMode": true, "ExitWorktree": true, "Glob": true,
	"Grep": true, "LS": true, "ListMcpResourcesTool": true, "LSP": true,
	"MultiEdit": true, "NotebookEdit": true, "Read": true, "ReadMcpResourceTool": true,
	"SendMessage": true, "Skill": true, "Task": true, "TaskCreate": true,
	"TaskGet": true, "TaskList": true, "TaskOutput": true, "TaskStop": true,
	"TaskUpdate": true, "TeamCreate": true, "TeamDelete": true, "TodoRead": true,
	"TodoWrite": true, "ToolSearch": true, "WebFetch": true, "WebSearch": true,
	"Write": true,
}

func IsClaudeBuiltinTool(name string) bool {
	return claudeBuiltinTools[name]
}

func IsClaudeMCPToolName(name string) bool {
	if len(name) == 0 || len(name) > 64 || !strings.HasPrefix(name, "mcp__") {
		return false
	}
	rest := strings.TrimPrefix(name, "mcp__")
	sep := strings.Index(rest, "__")
	if sep <= 0 || sep+2 >= len(rest) {
		return false
	}
	for _, c := range name {
		if !isToolNameChar(c) {
			return false
		}
	}
	return true
}

func isToolNameChar(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '_' || c == '-'
}

type ToolAliasTable struct {
	toAlias    map[string]string
	toOriginal map[string]string
}

func (t *ToolAliasTable) Len() int {
	if t == nil {
		return 0
	}
	return len(t.toAlias)
}

func (t *ToolAliasTable) AliasOf(original string) (string, bool) {
	if t == nil {
		return "", false
	}
	a, ok := t.toAlias[original]
	return a, ok
}

func (t *ToolAliasTable) OriginalOf(alias string) (string, bool) {
	if t == nil {
		return "", false
	}
	orig, ok := t.toOriginal[alias]
	return orig, ok
}

func AliasClaudeTools(body []byte, secret string) ([]byte, *ToolAliasTable, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return body, nil, nil
	}
	table := &ToolAliasTable{
		toAlias:    make(map[string]string),
		toOriginal: make(map[string]string),
	}
	reserved := make(map[string]bool)
	changed := false

	if rawTools, ok := root["tools"]; ok {
		rewritten, okTools := rewriteToolDeclarations(rawTools, secret, table, reserved)
		if okTools {
			root["tools"] = rewritten
			changed = true
		}
	}
	if len(table.toAlias) == 0 {
		return body, nil, nil
	}
	if rawChoice, ok := root["tool_choice"]; ok {
		if rewritten, okChoice := rewriteToolChoice(rawChoice, table); okChoice {
			root["tool_choice"] = rewritten
			changed = true
		}
	}
	if rawMsgs, ok := root["messages"]; ok {
		if rewritten, okMsgs := rewriteMessageToolUses(rawMsgs, table.toAlias); okMsgs {
			root["messages"] = rewritten
			changed = true
		}
	}
	if !changed {
		return body, nil, nil
	}
	out, err := marshalNoEscape(root)
	if err != nil {
		return nil, nil, err
	}
	return out, table, nil
}

func rewriteToolDeclarations(raw json.RawMessage, secret string, table *ToolAliasTable, reserved map[string]bool) (json.RawMessage, bool) {
	var tools []map[string]any
	if decodeJSONUseNumber(raw, &tools) != nil {
		return raw, false
	}
	for _, tool := range tools {
		if name, ok := tool["name"].(string); ok && name != "" {
			reserved[name] = true
		}
	}
	changed := false
	for _, tool := range tools {
		if typ, _ := tool["type"].(string); typ != "" && typ != "custom" {
			continue
		}
		name, _ := tool["name"].(string)
		if name == "" || IsClaudeBuiltinTool(name) || IsClaudeMCPToolName(name) {
			continue
		}
		alias, ok := table.toAlias[name]
		if !ok {
			alias, ok = allocateMCPAlias(secret, name, reserved)
			if !ok {
				continue
			}
			table.toAlias[name] = alias
			table.toOriginal[alias] = name
			reserved[alias] = true
		}
		tool["name"] = alias
		changed = true
	}
	if !changed {
		return raw, false
	}
	encoded, err := marshalNoEscape(tools)
	return encoded, err == nil
}

func rewriteToolChoice(raw json.RawMessage, table *ToolAliasTable) (json.RawMessage, bool) {
	var choice map[string]any
	if decodeJSONUseNumber(raw, &choice) != nil {
		return raw, false
	}
	name, _ := choice["name"].(string)
	alias, ok := table.toAlias[name]
	if !ok {
		return raw, false
	}
	choice["name"] = alias
	encoded, err := marshalNoEscape(choice)
	return encoded, err == nil
}

func rewriteMessageToolUses(raw json.RawMessage, mapping map[string]string) (json.RawMessage, bool) {
	var messages []map[string]any
	if decodeJSONUseNumber(raw, &messages) != nil {
		return raw, false
	}
	changed := false
	for _, msg := range messages {
		parts, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, part := range parts {
			blk, ok := part.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := blk["type"].(string)
			if typ != "tool_use" {
				continue
			}
			name, _ := blk["name"].(string)
			if mapped, found := mapping[name]; found {
				blk["name"] = mapped
				changed = true
			}
		}
	}
	if !changed {
		return raw, false
	}
	encoded, err := marshalNoEscape(messages)
	return encoded, err == nil
}

func (t *ToolAliasTable) UncloakUnary(status int, body []byte) (int, []byte, error) {
	if t == nil || len(t.toOriginal) == 0 || len(body) == 0 {
		return status, body, nil
	}
	var root map[string]any
	if decodeJSONUseNumber(body, &root) != nil {
		return status, body, nil
	}
	content, ok := root["content"].([]any)
	if !ok {
		return status, body, nil
	}
	changed := false
	for _, item := range content {
		blk, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := blk["type"].(string); typ != "tool_use" {
			continue
		}
		name, _ := blk["name"].(string)
		if orig, found := t.toOriginal[name]; found {
			blk["name"] = orig
			changed = true
		}
	}
	if !changed {
		return status, body, nil
	}
	out, err := marshalNoEscape(root)
	if err != nil {
		return status, body, err
	}
	return status, out, nil
}

func (t *ToolAliasTable) UncloakSSEData(data []byte) ([]byte, error) {
	if t == nil || len(t.toOriginal) == 0 || len(data) == 0 {
		return data, nil
	}
	var event map[string]any
	if decodeJSONUseNumber(data, &event) != nil {
		return data, nil
	}
	if typ, _ := event["type"].(string); typ != "content_block_start" {
		return data, nil
	}
	cb, ok := event["content_block"].(map[string]any)
	if !ok {
		return data, nil
	}
	if blkType, _ := cb["type"].(string); blkType != "tool_use" {
		return data, nil
	}
	name, _ := cb["name"].(string)
	orig, found := t.toOriginal[name]
	if !found {
		return data, nil
	}
	cb["name"] = orig
	return marshalNoEscape(event)
}

func (t *ToolAliasTable) UncloakSSEFrame(frame sse.RawFrame) ([]byte, error) {
	if !frame.HasData || t == nil || len(t.toOriginal) == 0 {
		return frame.Bytes, nil
	}
	rewritten, err := t.UncloakSSEData(frame.Data)
	if err != nil || string(rewritten) == string(frame.Data) {
		return frame.Bytes, err
	}
	return frame.ReplaceData(0, len(frame.Data), rewritten)
}

func allocateMCPAlias(secret, original string, reserved map[string]bool) (string, bool) {
	n := len(bip39Words)
	if n == 0 {
		return "", false
	}
	server := mcpServerComponent(secret)
	digest := mcpDigest(secret, "tool", original)
	base := int(binary.BigEndian.Uint16(digest[0:2])) % n
	for attempt := range n {
		word := bip39Words[(base+attempt)%n]
		alias := formatMCPAlias(server, word, original)
		if !reserved[alias] {
			return alias, true
		}
	}
	return "", false
}

func mcpServerComponent(secret string) string {
	d := mcpDigest(secret, "server", "")
	n := len(bip39Words)
	w1 := bip39Words[int(binary.BigEndian.Uint16(d[0:2]))%n]
	w2 := bip39Words[int(binary.BigEndian.Uint16(d[2:4]))%n]
	return w1 + "_" + w2
}

func formatMCPAlias(server, toolWord, original string) string {
	prefix := "mcp__" + server + "__" + toolWord + "_"
	maxLen := max(1, 64-len(prefix))
	return prefix + sanitizeSemanticSuffix(original, maxLen)
}

func sanitizeSemanticSuffix(original string, maxLen int) string {
	var b strings.Builder
	pendingSep := false
	for _, c := range original {
		if !isToolNameChar(c) {
			pendingSep = b.Len() > 0
			continue
		}
		if pendingSep && b.Len()+1 < maxLen {
			b.WriteByte('_')
		}
		pendingSep = false
		if b.Len() >= maxLen {
			break
		}
		b.WriteRune(c)
	}
	res := strings.Trim(b.String(), "_-")
	if res == "" {
		return "tool"
	}
	return res
}

func decodeJSONUseNumber(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func mcpDigest(secret, purpose, original string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("olp-claude-mcp-alias-v1\x00"))
	_, _ = mac.Write([]byte(purpose))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(original))
	var out [sha256.Size]byte
	copy(out[:], mac.Sum(nil))
	return out
}
