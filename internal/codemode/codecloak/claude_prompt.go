package codecloak

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	claudeCodeIdentityPrompt  = "You are Claude Code, Anthropic's official CLI for Claude."
	datePinMaxEntries         = 4096
	datePinTTL                = 24 * time.Hour
	maxClaudeCacheBreakpoints = 4
)

type datePinEntry struct {
	date      string
	expiresAt time.Time
}

type datePinStore struct {
	mu      sync.Mutex
	entries map[string]datePinEntry
}

func newDatePinStore() *datePinStore {
	return &datePinStore{entries: make(map[string]datePinEntry)}
}

func (s *datePinStore) Pin(sessionID string, now time.Time) string {
	today := now.UTC().Format("2006-01-02")
	sessionID = strings.TrimSpace(sessionID)
	if s == nil || sessionID == "" {
		return today
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]datePinEntry)
	}
	if entry, ok := s.entries[sessionID]; ok && now.Before(entry.expiresAt) {
		return entry.date
	}
	if len(s.entries) >= datePinMaxEntries {
		for k, v := range s.entries {
			if !now.Before(v.expiresAt) {
				delete(s.entries, k)
			}
		}
		if len(s.entries) >= datePinMaxEntries {
			s.entries = make(map[string]datePinEntry)
		}
	}
	s.entries[sessionID] = datePinEntry{date: today, expiresAt: now.Add(datePinTTL)}
	return today
}

func relocateClaudeSystemPrompt(body []byte, billingHeader, pinnedDate string, relocateCallerSystem bool) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parse claude body for system prompt: %w", err)
	}
	callerBlocks := extractCallerSystemBlocks(root["system"])
	var topSystem []map[string]any
	if billingHeader != "" {
		topSystem = append(topSystem, map[string]any{"type": "text", "text": billingHeader})
	}
	identityBlock := map[string]any{
		"type": "text",
		"text": claudeCodeIdentityPrompt,
	}
	if canAttachIdentityCacheControl(root, callerBlocks, relocateCallerSystem) {
		identityBlock["cache_control"] = map[string]any{"type": "ephemeral"}
	}
	topSystem = append(topSystem, identityBlock)
	if !relocateCallerSystem {
		topSystem = append(topSystem, callerBlocks...)
	} else {
		relocated, err := prependSystemReminderToFirstUser(root["messages"], callerBlocks, pinnedDate)
		if err != nil {
			return nil, err
		}
		if relocated != nil {
			root["messages"] = relocated
		}
	}
	encodedSys, err := marshalNoEscape(topSystem)
	if err != nil {
		return nil, err
	}
	root["system"] = encodedSys
	return marshalNoEscape(root)
}

func extractCallerSystemBlocks(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		text = stripBillingLineFromText(text)
		if strings.TrimSpace(text) == "" || strings.TrimSpace(text) == claudeCodeIdentityPrompt {
			return nil
		}
		return []map[string]any{{"type": "text", "text": text}}
	}
	var blocks []map[string]any
	if decodeJSONUseNumber(raw, &blocks) != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(blocks))
	for _, blk := range blocks {
		if typ, _ := blk["type"].(string); typ == "text" {
			t, _ := blk["text"].(string)
			if isBillingHeaderText(t) {
				rest := stripBillingLineFromText(t)
				if rest == "" {
					continue
				}
				blk["text"] = rest
				t = rest
			}
			if strings.TrimSpace(t) == claudeCodeIdentityPrompt {
				continue
			}
		}
		out = append(out, blk)
	}
	return out
}

func prependSystemReminderToFirstUser(rawMessages json.RawMessage, callerBlocks []map[string]any, pinnedDate string) (json.RawMessage, error) {
	if len(callerBlocks) == 0 && pinnedDate == "" {
		return nil, nil
	}
	var messages []map[string]any
	if err := decodeJSONUseNumber(rawMessages, &messages); err != nil || len(messages) == 0 {
		return nil, nil
	}
	var reminders []any
	if pinnedDate != "" {
		reminders = append(reminders, map[string]any{
			"type": "text",
			"text": "<system-reminder>\n# currentDate\nToday's date is " + pinnedDate + ".\n</system-reminder>",
		})
	}
	for _, blk := range callerBlocks {
		t, _ := blk["text"].(string)
		if strings.TrimSpace(t) == "" {
			continue
		}
		reminders = append(reminders, map[string]any{
			"type": "text",
			"text": "<system-reminder>\n" + t + "\n</system-reminder>",
		})
	}
	if len(reminders) == 0 {
		return nil, nil
	}
	for i, msg := range messages {
		role, _ := msg["role"].(string)
		if role != "user" {
			continue
		}
		existing := normalizeContentSlice(msg["content"])
		messages[i]["content"] = append(reminders, existing...)
		return marshalNoEscape(messages)
	}
	return nil, nil
}

func normalizeContentSlice(content any) []any {
	switch v := content.(type) {
	case string:
		return []any{map[string]any{"type": "text", "text": v}}
	case []any:
		return v
	default:
		return nil
	}
}

type cacheableBlock struct {
	Type         string          `json:"type"`
	CacheControl json.RawMessage `json:"cache_control"`
	Content      json.RawMessage `json:"content"`
}

func canAttachIdentityCacheControl(root map[string]json.RawMessage, callerBlocks []map[string]any, relocateCallerSystem bool) bool {
	if rawTop := bytes.TrimSpace(root["cache_control"]); len(rawTop) > 0 && !bytes.Equal(rawTop, []byte("null")) {
		return false
	}
	total, ok := countRawBlockCacheControls(root["tools"], false)
	if !ok {
		return false
	}
	if !relocateCallerSystem {
		n, ok := countMapBlockCacheControls(callerBlocks)
		if !ok {
			return false
		}
		total += n
	}
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}
	if len(root["messages"]) > 0 && json.Unmarshal(root["messages"], &messages) == nil {
		for _, msg := range messages {
			n, ok := countRawBlockCacheControls(msg.Content, true)
			if !ok {
				return false
			}
			total += n
		}
	}
	return total < maxClaudeCacheBreakpoints
}

func countRawBlockCacheControls(raw json.RawMessage, rejectNonDefaultTTL bool) (int, bool) {
	if len(raw) == 0 {
		return 0, true
	}
	var blocks []cacheableBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return 0, true
	}
	count := 0
	for _, blk := range blocks {
		present, ok := inspectCacheControl(blk.CacheControl, rejectNonDefaultTTL)
		if !ok {
			return 0, false
		}
		if present {
			count++
		}
		switch blk.Type {
		case "tool_result", "search_result", "mcp_tool_result":
			nested, ok := countRawBlockCacheControls(blk.Content, rejectNonDefaultTTL)
			if !ok {
				return 0, false
			}
			count += nested
		}
	}
	return count, true
}

func countMapBlockCacheControls(blocks []map[string]any) (int, bool) {
	count := 0
	for _, blk := range blocks {
		ctrl, exists := blk["cache_control"]
		if !exists || ctrl == nil {
			continue
		}
		m, ok := ctrl.(map[string]any)
		if !ok {
			return 0, false
		}
		if ttl, _ := m["ttl"].(string); ttl != "" && ttl != "5m" {
			return 0, false
		}
		count++
	}
	return count, true
}

func inspectCacheControl(raw json.RawMessage, rejectNonDefaultTTL bool) (bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, true
	}
	var spec struct {
		TTL string `json:"ttl"`
	}
	if json.Unmarshal(trimmed, &spec) != nil {
		return true, false
	}
	if rejectNonDefaultTTL && spec.TTL != "" && spec.TTL != "5m" {
		return true, false
	}
	return true, true
}
