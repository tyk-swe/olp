package audit

import (
	"bytes"
	"encoding/json"
	"strings"
)

// MaxPayloadBytes is the 64 KiB upper bound enforced on before_value and
// after_value JSONB payloads before they are inserted into olp.audit.
const MaxPayloadBytes = 65536

// RedactPayload marshals v, recursively strips sensitive credential/secret
// fields and secret-shaped string values, and enforces the 64 KiB payload cap
// (accounting for PostgreSQL jsonb::text formatting whitespace) so that neither
// olp.audit nor the olp.export_audit_record() SIEM trigger ever receives
// unredacted secrets or oversized payloads.
func RedactPayload(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	var raw []byte
	switch typed := v.(type) {
	case json.RawMessage:
		raw = typed
	case []byte:
		raw = typed
	default:
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			return nil
		}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}

	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	if decoded == nil {
		return nil
	}

	cleaned := sanitizeValue(decoded)
	if cleaned == nil {
		return nil
	}

	out, err := json.Marshal(cleaned)
	if err != nil {
		return nil
	}
	if pgJSONBTextSize(out) > MaxPayloadBytes {
		summary, err := json.Marshal(map[string]any{
			"_truncated":      true,
			"_original_bytes": len(out),
		})
		if err != nil {
			return nil
		}
		return json.RawMessage(summary)
	}
	return json.RawMessage(out)
}

func sanitizeValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, child := range val {
			if isSensitiveKey(k) {
				continue
			}
			if s, ok := child.(string); ok && isSensitiveValue(s) {
				continue
			}
			out[k] = sanitizeValue(child)
		}
		return out
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok && isSensitiveValue(s) {
				out = append(out, "[REDACTED]")
				continue
			}
			out = append(out, sanitizeValue(item))
		}
		return out
	case string:
		if isSensitiveValue(val) {
			return "[REDACTED]"
		}
		return val
	default:
		return val
	}
}

func isSensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	k = strings.ReplaceAll(k, "-", "_")
	if k == "" {
		return false
	}

	// Substrings that always identify secret or credential material.
	for _, sub := range []string{
		"secret",
		"password",
		"passphrase",
		"private_key",
		"privatekey",
		"signing_key",
		"decryption_key",
		"encryption_key",
		"sp_key",
		"saml_key",
		"ciphertext",
		"credential_value",
		"credentials_encrypted",
		"recovery_code",
		"backup_code",
	} {
		if strings.Contains(k, sub) {
			return true
		}
	}

	// Exact sensitive key names.
	switch k {
	case "api_key", "apikey", "raw_key", "access_key", "master_key",
		"token", "raw_token", "access_token", "refresh_token", "id_token",
		"bearer_token", "session_token", "setup_token", "invitation_token",
		"authorization", "cookie", "set_cookie", "x_api_key",
		"digest", "hash", "pem", "private_pem", "tls_key", "client_key", "cert_key":
		return true
	}

	// Suffixes that denote raw credential values or digests/hashes.
	for _, suffix := range []string{
		"_api_key",
		"_token",
		"_digest",
		"_hash",
		"_private_pem",
		"_tls_key",
		"_client_key",
	} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}

	return false
}

func isSensitiveValue(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	for _, prefix := range []string{
		"olp_",
		"olpm_",
		"sk-",
		"sk_",
		"Bearer ",
		"Basic ",
	} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	if strings.Contains(trimmed, "-----BEGIN ") && strings.Contains(trimmed, "PRIVATE KEY-----") {
		return true
	}
	return false
}

// pgJSONBTextSize returns a tight upper bound on octet_length(value::text) in
// PostgreSQL, which adds a space after each ':' and ',' outside string literals.
func pgJSONBTextSize(compact []byte) int {
	extra := 0
	inString := false
	escaped := false
	for _, b := range compact {
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch b {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
		case ':', ',':
			extra++
		}
	}
	return len(compact) + extra
}
