package cloak

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

func deriveClaudeDeviceID(accountSeed, sessionID string) string {
	poolSlot := 0
	if sessionID != "" {
		slotHash := sha256.Sum256([]byte("olp-claude-slot\x00" + sessionID))
		poolSlot = int(slotHash[0]) % 4
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("olp-claude-device-v1\x00%s\x00%d", accountSeed, poolSlot)))
	return hex.EncodeToString(sum[:])
}

func applyClaudeMetadataUserID(body []byte, deviceID, accountUUID, sessionID string) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parse claude body for metadata: %w", err)
	}
	meta := make(map[string]json.RawMessage)
	if rawMeta, ok := root["metadata"]; ok && len(rawMeta) > 0 && string(bytes.TrimSpace(rawMeta)) != "null" {
		if err := json.Unmarshal(rawMeta, &meta); err != nil {
			return nil, fmt.Errorf("parse claude metadata object: %w", err)
		}
	}
	var existing string
	if rawUID, ok := meta["user_id"]; ok {
		_ = json.Unmarshal(rawUID, &existing)
	}
	userIDJSON, err := buildOrderedClaudeUserID(existing, deviceID, accountUUID, sessionID)
	if err != nil {
		return nil, err
	}
	encodedUID, err := marshalNoEscape(string(userIDJSON))
	if err != nil {
		return nil, err
	}
	meta["user_id"] = encodedUID
	encodedMeta, err := marshalNoEscape(meta)
	if err != nil {
		return nil, err
	}
	root["metadata"] = encodedMeta
	return marshalNoEscape(root)
}

func buildOrderedClaudeUserID(existing, deviceID, accountUUID, sessionID string) ([]byte, error) {
	type extraField struct {
		key string
		val json.RawMessage
	}
	var extras []extraField
	trimmed := bytes.TrimSpace([]byte(existing))
	if len(trimmed) >= 2 && trimmed[0] == '{' && json.Valid(trimmed) {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if _, err := dec.Token(); err == nil {
			seen := make(map[string]bool)
			for dec.More() {
				tok, errTok := dec.Token()
				if errTok != nil {
					break
				}
				key, ok := tok.(string)
				if !ok || seen[key] {
					continue
				}
				seen[key] = true
				var val json.RawMessage
				if dec.Decode(&val) != nil {
					break
				}
				if key != "device_id" && key != "account_uuid" && key != "session_id" {
					extras = append(extras, extraField{key: key, val: val})
				}
			}
		}
	}

	var out bytes.Buffer
	out.WriteString(`{"device_id":`)
	writeQuotedJSON(&out, deviceID)
	out.WriteString(`,"account_uuid":`)
	writeQuotedJSON(&out, accountUUID)
	out.WriteString(`,"session_id":`)
	writeQuotedJSON(&out, sessionID)
	for _, ex := range extras {
		out.WriteByte(',')
		writeQuotedJSON(&out, ex.key)
		out.WriteByte(':')
		out.Write(ex.val)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

func writeQuotedJSON(buf *bytes.Buffer, val string) {
	encoded, _ := marshalNoEscape(val)
	buf.Write(encoded)
}

func resolveClaudeSessionUUID(input RequestInput) string {
	seed := claudeIdentitySeed(input)
	for _, candidate := range []string{
		strings.TrimSpace(getHeaderCI(input.Headers, "X-Claude-Code-Session-Id")),
		strings.TrimSpace(input.SessionID),
		strings.TrimSpace(input.ConversationID),
	} {
		if candidate == "" {
			continue
		}
		if parsed, err := uuid.Parse(candidate); err == nil {
			candidate = parsed.String()
		}
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-claude-session\x00"+seed+"\x00"+candidate)).String()
	}
	return uuid.NewString()
}

func deriveClaudePromptHeaderUUID(input RequestInput, promptID string) string {
	seed := claudeIdentitySeed(input)
	if parsed, err := uuid.Parse(promptID); err == nil {
		promptID = parsed.String()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-claude-prompt-header\x00"+seed+"\x00"+promptID)).String()
}

func resolveClaudeAccountUUID(input RequestInput) string {
	raw := strings.TrimSpace(input.AccountUUID)
	if raw != "" {
		trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "claude:"))
		if parsed, err := uuid.Parse(trimmed); err == nil {
			return parsed.String()
		}
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-claude-account\x00"+raw)).String()
	}
	seed := claudeIdentitySeed(input)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-claude-account\x00"+seed)).String()
}

func claudeIdentitySeed(input RequestInput) string {
	if s := strings.TrimSpace(input.AccountID); s != "" {
		return s
	}
	if s := strings.TrimSpace(input.AccountUUID); s != "" {
		return s
	}
	return "default"
}

func extractFirstUserText(body []byte) string {
	var parsed struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	for _, msg := range parsed.Messages {
		if msg.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(msg.Content, &text) == nil {
			return text
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(msg.Content, &parts) == nil {
			for _, part := range parts {
				if part.Type == "text" && part.Text != "" {
					return part.Text
				}
			}
		}
	}
	return ""
}
