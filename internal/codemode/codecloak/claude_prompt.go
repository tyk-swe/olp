package codecloak

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	ClaudeCodeIdentityPrompt = "You are Claude Code, Anthropic's official CLI for Claude."
	datePinMaxEntries        = 4096
	datePinTTL               = 24 * time.Hour
)

type datePinEntry struct {
	date      string
	expiresAt time.Time
}

type DatePinStore struct {
	mu      sync.Mutex
	entries map[string]datePinEntry
}

func NewDatePinStore() *DatePinStore {
	return &DatePinStore{entries: make(map[string]datePinEntry)}
}

func (s *DatePinStore) Pin(sessionID string, now time.Time) string {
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

func RelocateClaudeSystemPrompt(body []byte, billingHeader, pinnedDate string, relocateCallerSystem bool) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parse claude body for system prompt: %w", err)
	}
	callerBlocks := extractCallerSystemBlocks(root["system"])
	topSystem := make([]map[string]any, 0, 2+len(callerBlocks))
	if billingHeader != "" {
		topSystem = append(topSystem, map[string]any{"type": "text", "text": billingHeader})
	}
	topSystem = append(topSystem, map[string]any{
		"type":          "text",
		"text":          ClaudeCodeIdentityPrompt,
		"cache_control": map[string]any{"type": "ephemeral"},
	})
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
		if strings.TrimSpace(text) == "" || strings.TrimSpace(text) == ClaudeCodeIdentityPrompt {
			return nil
		}
		return []map[string]any{{"type": "text", "text": text}}
	}
	var blocks []map[string]any
	if json.Unmarshal(raw, &blocks) != nil {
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
			if strings.TrimSpace(t) == ClaudeCodeIdentityPrompt {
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
	if err := json.Unmarshal(rawMessages, &messages); err != nil || len(messages) == 0 {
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
