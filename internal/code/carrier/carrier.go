package carrier

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const Prefix = "olpr1."
const MaxPayload = 256 << 10

type Item struct {
	Native json.RawMessage `json:"native"`
	Before string          `json:"before"`
}

type Payload struct {
	Account string `json:"account"`
	Model   string `json:"model"`
	Items   []Item `json:"items"`
}

type Digester interface {
	Digest(secrets.DigestPurpose, string) []byte
}

func Key(d Digester, route, apiKey, adapter string) (cipher.AEAD, error) {
	owner, err := json.Marshal([3]string{route, apiKey, adapter})
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(d.Digest(secrets.CodeReasoningCarrierDigest, string(owner)))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func Seal(aead cipher.AEAD, p Payload) (string, bool) {
	if len(p.Items) == 0 {
		return "", false
	}
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > MaxPayload {
		return "", false
	}
	return Prefix + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, raw, nil)), true
}

func Open(aead cipher.AEAD, envelope string) (Payload, bool) {
	encoded, ok := strings.CutPrefix(envelope, Prefix)
	if !ok || len(encoded) > base64.RawURLEncoding.EncodedLen(MaxPayload+aead.Overhead()) || strings.ContainsAny(encoded, "\r\n") {
		return Payload{}, false
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return Payload{}, false
	}
	raw, err := aead.Open(nil, nil, data, nil)
	if err != nil {
		return Payload{}, false
	}
	var p Payload
	if json.Unmarshal(raw, &p) != nil || len(p.Items) == 0 {
		return Payload{}, false
	}
	return p, true
}
