package jsonstr

import (
	"bytes"
	"encoding/json"
)

// IsPlain reports whether s can be encoded as a JSON string by wrapping it in
// quotes verbatim while matching encoding/json.Marshal's HTML-safe output.
func IsPlain(s string) bool {
	for i := range len(s) {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			return false
		}
	}
	return true
}

// Append appends the JSON-encoded form of s to dst, matching encoding/json.Marshal.
func Append(dst []byte, s string) []byte {
	if !IsPlain(s) {
		encoded, _ := json.Marshal(s)
		return append(dst, encoded...)
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}

// Write writes the JSON-encoded form of s to out, matching encoding/json.Marshal.
func Write(out *bytes.Buffer, s string) {
	if !IsPlain(s) {
		encoded, _ := json.Marshal(s)
		out.Write(encoded)
		return
	}
	out.WriteByte('"')
	out.WriteString(s)
	out.WriteByte('"')
}
