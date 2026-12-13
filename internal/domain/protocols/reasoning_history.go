package protocols

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"hash"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

const ReplayPrefix = "olpr2."
const LegacyReplayPrefix = "olpr1."

func historyField(family wire.Format) string {
	switch family {
	case wire.Responses, wire.InputTokens:
		return "input"
	case wire.Gemini, wire.GeminiStream, wire.GeminiCount:
		return "contents"
	default:
		return "messages"
	}
}

func assistant(family wire.Format, v oif.Value) bool {
	if family == wire.Responses || family == wire.InputTokens {
		switch fieldText(v, "type") {
		case "function_call", "custom_tool_call", "reasoning":
			return true
		}
	}
	if family.Surface() == "gemini" {
		return fieldText(v, "role") == "model"
	}
	return fieldText(v, "role") == "assistant"
}

func replayValue(family wire.Format, v oif.Value) string {
	switch family {
	case wire.Responses, wire.InputTokens:
		if fieldText(v, "type") == "reasoning" {
			return fieldText(v, "encrypted_content")
		}
	case wire.Anthropic, wire.AnthropicCount:
		if fieldText(v, "type") == "thinking" {
			return fieldText(v, "signature")
		}
	case wire.Gemini, wire.GeminiStream, wire.GeminiCount:
		sig := fieldText(v, "thoughtSignature")
		if sig == "" {
			sig = fieldText(v, "thought_signature")
		}
		if strings.HasPrefix(sig, "b2xwcj") {
			if bytes, err := base64.StdEncoding.DecodeString(sig); err == nil {
				return string(bytes)
			}
		}
	case wire.Chat:
		return fieldText(wire.Field(v, "olp"), "reasoning_state")
	}
	return ""
}

func isReplay(value string) bool {
	return strings.HasPrefix(value, ReplayPrefix) || strings.HasPrefix(value, LegacyReplayPrefix)
}

func historyBlocks(family wire.Format, message oif.Value) []oif.Value {
	switch family {
	case wire.Gemini, wire.GeminiStream, wire.GeminiCount:
		return wire.Field(message, "parts").Elements()
	case wire.Anthropic, wire.AnthropicCount, wire.Bedrock:
		return wire.Field(message, "content").Elements()
	default:
		return []oif.Value{message}
	}
}

func HasReplayEnvelope(doc oif.Document, family wire.Format) bool {
	return maybeReplay(doc) && len(replayHistory(doc, family)) != 0
}

func maybeReplay(doc oif.Document) bool {
	return strings.Contains(doc.Raw(), "olpr") || strings.Contains(doc.Raw(), "b2xwcj") || strings.Contains(doc.Raw(), `\u`)
}

func HasReasoningHistory(doc oif.Document, family wire.Format) bool {
	return hasReasoningHistory(doc, family, false)
}

func HasForeignReasoning(doc oif.Document, family wire.Format) bool {
	return hasReasoningHistory(doc, family, true)
}

func hasReasoningHistory(doc oif.Document, family wire.Format, foreign bool) bool {
	for _, m := range wire.Field(doc.Root(), historyField(family)).Elements() {
		if !assistant(family, m) {
			continue
		}
		for _, b := range historyBlocks(family, m) {
			if foreign && isReplay(replayValue(family, b)) {
				continue
			}
			switch family {
			case wire.Chat:
				if wire.Present(wire.Field(b, "encrypted_content")) || wire.Present(wire.Field(b, "reasoning_details")) || wire.Present(wire.Field(b, "reasoning_content")) || wire.Present(wire.Field(b, "reasoning")) || replayValue(family, b) != "" {
					return true
				}
			case wire.Gemini, wire.GeminiStream:
				if fieldText(b, "thoughtSignature") != "" || fieldText(b, "thought_signature") != "" {
					return true
				}
			case wire.Bedrock:
				if wire.Present(wire.Field(b, "reasoningContent")) {
					return true
				}
			default:
				if fieldText(b, "type") == "redacted_thinking" || replayValue(family, b) != "" {
					return true
				}
			}
		}
	}
	return false
}

func replayChange(path string, value json.RawMessage) oif.Change {
	return oif.Change{Pointer: path, Value: string(value), Remove: value == nil, Origin: oif.TransformedMapping, Reason: "reasoning history"}
}

func StripReplay(doc oif.Document, family wire.Format) (oif.Document, bool, error) {
	if !maybeReplay(doc) {
		return doc, false, nil
	}
	key := historyField(family)
	entries := wire.Field(doc.Root(), key)
	var changes []oif.Change
	kept := []json.RawMessage{}
	var removed []int
	for i, entry := range entries.Elements() {
		path := "/" + key + "/" + strconv.Itoa(i)
		if !assistant(family, entry) {
			if key == "input" {
				kept = append(kept, entry.Bytes())
			}
			continue
		}
		if key == "input" {
			if !isReplay(replayValue(family, entry)) {
				kept = append(kept, entry.Bytes())
			}
			continue
		}
		if family == wire.Chat {
			if isReplay(replayValue(family, entry)) {
				p := "/olp/reasoning_state"
				if wire.Field(entry, "olp").Len() == 1 {
					p = "/olp"
				}
				changes = append(changes, replayChange(path+p, nil))
				if wire.Present(wire.Field(entry, "reasoning_content")) {
					changes = append(changes, replayChange(path+"/reasoning_content", nil))
				}
			}
			continue
		}
		blocks := historyBlocks(family, entry)
		if !slices.ContainsFunc(blocks, func(b oif.Value) bool { return isReplay(replayValue(family, b)) }) {
			continue
		}
		partField := "/content"
		if key == "contents" {
			partField = "/parts"
		}
		var visible []json.RawMessage
		for _, b := range blocks {
			if !isReplay(replayValue(family, b)) {
				visible = append(visible, b.Bytes())
			} else if key == "contents" && (wire.Present(wire.Field(b, "functionCall")) || fieldText(b, "text") != "" && wire.Field(b, "thought").Raw() != "true") {
				obj, err := object(b.Bytes())
				if err != nil {
					return doc, false, err
				}
				delete(obj, "thoughtSignature")
				delete(obj, "thought_signature")
				visible = append(visible, raw(obj))
			}
		}
		if len(visible) == 0 {
			removed = append(removed, i)
		} else {
			changes = append(changes, replayChange(path+partField, raw(visible)))
		}
	}
	if key == "input" && entries.Kind() == oif.Array && len(kept) < entries.Len() {
		changes = append(changes, replayChange("/input", raw(kept)))
	}
	if len(changes) == 0 && len(removed) == 0 {
		return doc, false, nil
	}
	stripped, err := oif.Apply(doc, changes)
	if err != nil || len(removed) == 0 {
		return stripped, true, err
	}
	remaining := make([]json.RawMessage, 0, entries.Len()-len(removed))
	for i, m := range wire.Field(stripped.Root(), key).Elements() {
		if _, drop := slices.BinarySearch(removed, i); !drop {
			remaining = append(remaining, m.Bytes())
		}
	}
	result, applyErr := oif.Apply(stripped, []oif.Change{replayChange("/"+key, raw(remaining))})
	return result, true, applyErr
}

type carriedTurn struct {
	tokens  []string
	display strings.Builder
}

func replayHistory(doc oif.Document, family wire.Format) map[int]*carriedTurn {
	byTurn := map[int]*carriedTurn{}
	var turn *carriedTurn
	ordinal, inside := 0, false
	for _, m := range wire.Field(doc.Root(), historyField(family)).Elements() {
		if !assistant(family, m) {
			inside = false
			continue
		}
		if !inside {
			ordinal++
			turn = &carriedTurn{}
			inside = true
		}
		for _, b := range historyBlocks(family, m) {
			if token := replayValue(family, b); isReplay(token) {
				turn.tokens = append(turn.tokens, token)
				byTurn[ordinal] = turn
			}
			switch family {
			case wire.Responses:
				if fieldText(b, "type") == "reasoning" {
					for _, part := range wire.Field(b, "summary").Elements() {
						turn.display.WriteString(fieldText(part, "text"))
					}
				}
			case wire.Anthropic:
				turn.display.WriteString(fieldText(b, "thinking"))
			case wire.Gemini, wire.GeminiStream:
				if wire.Field(b, "thought").Raw() == "true" {
					turn.display.WriteString(fieldText(b, "text"))
				}
			case wire.Chat:
				turn.display.WriteString(wire.ChatReasoningText(b))
			}
		}
	}
	return byTurn
}

func fingerprintDocument(doc oif.Document, family wire.Format) (oif.Document, error) {
	if family != wire.Anthropic || !strings.Contains(doc.Raw(), "cache_control") {
		return doc, nil
	}
	var changes []oif.Change
	omit := func(blocks oif.Value, path string) {
		for i, block := range blocks.Elements() {
			if _, ok := block.Lookup("cache_control"); ok {
				changes = append(changes, replayChange(path+"/"+strconv.Itoa(i)+"/cache_control", nil))
			}
		}
	}
	omit(wire.Field(doc.Root(), "tools"), "/tools")
	omit(wire.Field(doc.Root(), "system"), "/system")
	for i, message := range wire.Field(doc.Root(), "messages").Elements() {
		omit(wire.Field(message, "content"), "/messages/"+strconv.Itoa(i)+"/content")
	}
	return oif.Apply(doc, changes)
}

func ReplayFingerprint(native oif.Document, family wire.Format) ([]byte, error) {
	doc, err := fingerprintDocument(native, family)
	if err != nil {
		return nil, err
	}
	h := prefixDigest(doc)
	for _, m := range wire.Field(doc.Root(), historyField(family)).Elements() {
		hashEntry(h, m)
	}
	return h.Sum(nil), nil
}

func prefixDigest(doc oif.Document) hash.Hash {
	h := sha256.New()
	for _, path := range []string{"/instructions", "/system", "/systemInstruction", "/tools", "/toolConfig/tools", "/text/format", "/output_config/format", "/outputConfig", "/response_format", "/generationConfig/responseSchema", "/generationConfig/responseJsonSchema", "/safety_identifier"} {
		if v, ok := doc.Lookup(path); ok {
			h.Write([]byte(path))
			hashEntry(h, v)
		}
	}
	return h
}

func hashEntry(h hash.Hash, v oif.Value) {
	h.Write(canonical.Encode(v))
	h.Write([]byte{'\n'})
}

func echoedTurn(family wire.Format, entries []oif.Value, client wire.Format, display string) [32]byte {
	var turn assistantTurn
	for _, entry := range entries {
		if family == wire.Chat {
			turn.chat(entry, vendors.NoReasoningHistory)
			continue
		}
		for j, block := range historyBlocks(family, entry) {
			if err := turn.block(family, block, j); err != nil {
				return [32]byte{}
			}
		}
	}
	return turn.echo(client, display)
}

func restoredItems(family wire.Format, turn ReplayTurn, first oif.Value) []json.RawMessage {
	switch family {
	case wire.Responses:
		return turn.Items
	case wire.Gemini:
		return []json.RawMessage{raw(Object{"role": raw("model"), "parts": raw(turn.Items)})}
	case wire.Chat:
		message, _ := object(first.Bytes())
		state, _ := object(turn.Items[0])
		for k, v := range state {
			message[k] = v
		}
		return []json.RawMessage{raw(message)}
	default:
		return []json.RawMessage{raw(Object{"role": raw("assistant"), "content": raw(turn.Items)})}
	}
}

type ReplayReader interface {
	Open(string, []byte, [32]byte) (ReplayTurn, bool)
	Drop(string)
}

func RestoreReplay(source oif.Document, client wire.Format, native oif.Document, family wire.Format, reader ReplayReader) (oif.Document, []byte, error) {
	fingerprint, err := fingerprintDocument(native, family)
	if err != nil {
		return native, nil, err
	}
	h := prefixDigest(fingerprint)
	key := historyField(family)
	prefixEntries := wire.Field(fingerprint.Root(), key)
	entries := wire.Field(native.Root(), key).Elements()
	tokens := replayHistory(source, client)
	var history []json.RawMessage
	ordinal := 0
	for i := 0; i < len(entries); {
		end := i + 1
		var restored []json.RawMessage
		if assistant(family, entries[i]) {
			ordinal++
			for end < len(entries) && assistant(family, entries[end]) {
				end++
			}
			if carried := tokens[ordinal]; carried != nil {
				if len(carried.tokens) != 1 || family == wire.Chat && end != i+1 {
					reader.Drop("ambiguous")
				} else if turn, ok := reader.Open(carried.tokens[0], h.Sum(nil), echoedTurn(family, entries[i:end], client, carried.display.String())); ok {
					restored = restoredItems(family, turn, entries[i])
				}
				delete(tokens, ordinal)
			}
		}
		if restored != nil {
			if history == nil {
				history = make([]json.RawMessage, 0, len(entries))
				for _, m := range entries[:i] {
					history = append(history, m.Bytes())
				}
			}
			for _, item := range restored {
				parsed, err := oif.ParseJSON(item, native.Limits())
				if err != nil {
					return native, nil, err
				}
				hashEntry(h, parsed.Root())
				history = append(history, item)
			}
		} else {
			for j, m := range entries[i:end] {
				hashEntry(h, prefixEntries.Elem(i+j))
				if history != nil {
					history = append(history, m.Bytes())
				}
			}
		}
		i = end
	}
	if len(tokens) > 0 {
		reader.Drop("unmatched")
	}
	if history == nil {
		return native, h.Sum(nil), nil
	}
	result, err := oif.Apply(native, []oif.Change{replayChange("/"+key, raw(history))})
	return result, h.Sum(nil), err
}
