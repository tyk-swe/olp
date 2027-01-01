package cloak

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/pierrec/xxHash/xxHash64"
	"github.com/tyk-swe/olp/internal/code"
)

const (
	claudeFingerprintSalt        = "59cf53e54c78"
	claudeCCHSeed         uint64 = 0x4D659218E32A3268
	claudeCCHLength              = 5
	claudeCCHZero                = "00000"
	billingHeaderPrefix          = "x-anthropic-billing-header:"
)

func computeClaudeBuildHash(firstUserText, version string) string {
	units := utf16.Encode([]rune(firstUserText))
	var sampled [3]uint16
	for i, idx := range [...]int{4, 7, 20} {
		sampled[i] = '0'
		if idx < len(units) {
			sampled[i] = units[idx]
		}
	}
	input := claudeFingerprintSalt + string(utf16.Decode(sampled[:])) + version
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])[:3]
}

func generateBillingHeader(firstUserText string, isSubagent bool, prevReq, promptID, turnOrigin string) string {
	buildHash := computeClaudeBuildHash(firstUserText, code.ClaudeCLIVersion)
	var b strings.Builder
	b.WriteString(billingHeaderPrefix)
	b.WriteString(" cc_version=")
	b.WriteString(code.ClaudeCLIVersion)
	b.WriteByte('.')
	b.WriteString(buildHash)
	b.WriteString("; cc_entrypoint=cli; cch=00000;")
	if isSubagent {
		b.WriteString(" cc_is_subagent=true;")
	}
	if prevReq != "" {
		b.WriteString(" cc_prev_req=")
		b.WriteString(prevReq)
		b.WriteByte(';')
	}
	if promptID != "" {
		b.WriteString(" cc_prompt_id=")
		b.WriteString(promptID)
		b.WriteByte(';')
	}
	if turnOrigin == "human" {
		b.WriteString(" cc_turn_origin=human;")
	}
	return b.String()
}

func ensureClaudeBillingCCHPlaceholder(body []byte, fallbackBilling string) ([]byte, error) {
	if _, ok := findCCHDigitsOffset(body); ok {
		return body, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parse claude request for cch placeholder: %w", err)
	}
	sysRaw, hasSystem := root["system"]
	if !hasSystem {
		if fallbackBilling == "" {
			return body, nil
		}
		block := map[string]any{"type": "text", "text": fallbackBilling}
		encoded, err := json.Marshal([]any{block})
		if err != nil {
			return nil, err
		}
		root["system"] = encoded
		return marshalNoEscape(root)
	}
	updatedSys, changed := ensureSystemBillingPlaceholder(sysRaw, fallbackBilling)
	if !changed {
		return body, nil
	}
	root["system"] = updatedSys
	return marshalNoEscape(root)
}

func ensureSystemBillingPlaceholder(sysRaw json.RawMessage, fallbackBilling string) (json.RawMessage, bool) {
	var str string
	if json.Unmarshal(sysRaw, &str) == nil {
		if isBillingHeaderText(str) {
			withCCH, ok := insertCCHPlaceholder(str)
			if !ok {
				return sysRaw, false
			}
			encoded, err := marshalNoEscape(withCCH)
			return encoded, err == nil
		}
		if fallbackBilling == "" {
			return sysRaw, false
		}
		blocks := []map[string]any{
			{"type": "text", "text": fallbackBilling},
			{"type": "text", "text": str},
		}
		encoded, err := marshalNoEscape(blocks)
		return encoded, err == nil
	}
	var blocks []map[string]any
	if json.Unmarshal(sysRaw, &blocks) != nil {
		return sysRaw, false
	}
	if len(blocks) > 0 {
		if text, ok := blocks[0]["text"].(string); ok && isBillingHeaderText(text) {
			withCCH, inserted := insertCCHPlaceholder(text)
			if !inserted {
				return sysRaw, false
			}
			blocks[0]["text"] = withCCH
			encoded, err := marshalNoEscape(blocks)
			return encoded, err == nil
		}
	}
	if fallbackBilling == "" {
		return sysRaw, false
	}
	prepended := append([]map[string]any{{"type": "text", "text": fallbackBilling}}, blocks...)
	encoded, err := marshalNoEscape(prepended)
	return encoded, err == nil
}

func insertCCHPlaceholder(billingText string) (string, bool) {
	if _, ok := findCCHInBytes([]byte(billingText)); ok {
		return billingText, false
	}
	idx := strings.Index(billingText, "cc_entrypoint=")
	if idx < 0 {
		return billingText, false
	}
	semi := strings.IndexByte(billingText[idx:], ';')
	if semi < 0 {
		return billingText, false
	}
	at := idx + semi + 1
	return billingText[:at] + " cch=00000;" + billingText[at:], true
}

func signClaudeBodyCCH(body []byte) ([]byte, error) {
	offset, ok := findCCHDigitsOffset(body)
	if !ok {
		return body, nil
	}
	unsigned := bytes.Clone(body)
	copy(unsigned[offset:offset+claudeCCHLength], claudeCCHZero)
	normalized, err := normalizeCCHInput(unsigned)
	if err != nil {
		return nil, fmt.Errorf("normalize claude cch input: %w", err)
	}
	hasher := xxHash64.New(claudeCCHSeed)
	if _, err := hasher.Write(normalized); err != nil {
		return nil, fmt.Errorf("hash claude cch input: %w", err)
	}
	cch := fmt.Sprintf("%05x", hasher.Sum64()&0xFFFFF)
	copy(unsigned[offset:offset+claudeCCHLength], cch)
	return unsigned, nil
}

// StripBillingHeader removes Anthropic billing header lines or blocks from the
// top-level system field of a Messages request body, reporting whether the body
// was modified.
func StripBillingHeader(body []byte) ([]byte, bool) {
	if len(body) == 0 || !bytes.Contains(body, []byte(billingHeaderPrefix)) {
		return body, false
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil {
		return body, false
	}
	sysRaw, ok := root["system"]
	if !ok {
		return body, false
	}
	var sysStr string
	if json.Unmarshal(sysRaw, &sysStr) == nil {
		if !isBillingHeaderText(sysStr) {
			return body, false
		}
		cleaned := stripBillingLineFromText(sysStr)
		if cleaned == "" {
			delete(root, "system")
		} else {
			encoded, err := marshalNoEscape(cleaned)
			if err != nil {
				return body, false
			}
			root["system"] = encoded
		}
		out, err := marshalNoEscape(root)
		if err != nil {
			return body, false
		}
		return out, true
	}
	var blocks []json.RawMessage
	if json.Unmarshal(sysRaw, &blocks) != nil {
		return body, false
	}
	kept, changed := stripBillingBlocks(blocks)
	if !changed {
		return body, false
	}
	if len(kept) == 0 {
		delete(root, "system")
	} else {
		encoded, err := marshalNoEscape(kept)
		if err != nil {
			return body, false
		}
		root["system"] = encoded
	}
	out, err := marshalNoEscape(root)
	if err != nil {
		return body, false
	}
	return out, true
}

func stripBillingHeader(body []byte) []byte {
	out, _ := StripBillingHeader(body)
	return out
}

func stripBillingBlocks(blocks []json.RawMessage) ([]json.RawMessage, bool) {
	kept := make([]json.RawMessage, 0, len(blocks))
	changed := false
	for _, raw := range blocks {
		var blk map[string]any
		if json.Unmarshal(raw, &blk) != nil {
			kept = append(kept, raw)
			continue
		}
		typ, _ := blk["type"].(string)
		text, _ := blk["text"].(string)
		if typ == "text" && isBillingHeaderText(text) {
			changed = true
			rest := stripBillingLineFromText(text)
			if rest != "" {
				blk["text"] = rest
				if encoded, err := marshalNoEscape(blk); err == nil {
					kept = append(kept, encoded)
				}
			}
			continue
		}
		kept = append(kept, raw)
	}
	return kept, changed
}

func isBillingHeaderText(text string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(text, unicode.IsSpace), billingHeaderPrefix)
}

func stripBillingLineFromText(text string) string {
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	if !strings.HasPrefix(trimmed, billingHeaderPrefix) {
		return text
	}
	_, rest, hasNewline := strings.Cut(trimmed, "\n")
	if !hasNewline {
		return ""
	}
	return strings.TrimLeft(rest, "\r\n")
}
