// Package secrets owns secret input, domain-separated digests, and record-bound
// encryption. Errors deliberately contain no input or cryptographic material.
package secrets

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"os"
	"strings"
	"sync"

	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"golang.org/x/sys/unix"
)

func ReadFile(path string) ([]byte, error) {
	data, err := ReadRawFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("secret file must contain 1–65536 bytes")
	}
	return trimmed, nil
}

func ReadRawFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot read secret file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("cannot stat secret file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("secret file must be regular")
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return nil, fmt.Errorf("cannot read secret file: %w", err)
	}
	if len(data) == 0 || len(data) > 65536 {
		return nil, errors.New("secret file must contain 1–65536 bytes")
	}
	return data, nil
}

func ReadBootstrapToken(path string) (string, bool) {
	data, err := ReadRawFile(path)
	trimmed := bytes.TrimSpace(data)
	if err != nil || len(trimmed) < 32 || len(trimmed) > 256 {
		return "", false
	}
	return string(trimmed), true
}

func ParseBearer(raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil || len(value) < 1 || len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
		return nil, errors.New("Supply bounded bearer material, or null to remove it.")
	}
	return []byte(value), nil
}

func DecodeKey(raw string) ([]byte, error) {
	if b, err := hex.DecodeString(raw); err == nil && len(b) == 32 {
		return b, nil
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := encoding.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("key must encode exactly 32 bytes as hex or base64")
}

func MCPPrivateKey(material []byte) (ed25519.PrivateKey, error) {
	if len(material) > 8192 {
		return nil, errors.New("signing key exceeds size limit")
	}
	block, rest := pem.Decode(material)
	if block == nil || block.Type != "PRIVATE KEY" || len(rest) != 0 {
		return nil, errors.New("use a PKCS8 Ed25519 private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	clear(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid PKCS8 private key")
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("use an Ed25519 private key")
	}
	return key, nil
}

type KeyRing struct {
	Active int
	aeads  map[int]cipher.AEAD
}

type SecretStore struct {
	Installation string
	Keys         *KeyRing
}

func (k *KeyRing) String() string { return "KeyRing([REDACTED])" }

type KeyUnwrapper interface {
	Unwrap(context.Context, store.WrappedKey) ([]byte, error)
}

func LoadRingWithUnwrapper(ctx context.Context, path string, unwrapper KeyUnwrapper) (*KeyRing, error) {
	data, err := ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	return ParseRingWithUnwrapper(ctx, data, unwrapper)
}

func ParseRingWithUnwrapper(ctx context.Context, data []byte, unwrapper KeyUnwrapper) (_ *KeyRing, resultErr error) {
	type entry struct {
		Version int               `json:"version"`
		Key     *string           `json:"key,omitempty"`
		Wrapped *store.WrappedKey `json:"wrapped,omitempty"`
	}
	var doc struct {
		Active int     `json:"active_version"`
		Keys   []entry `json:"keys"`
	}
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("{")) {
		if json.Unmarshal(trimmed, &doc) != nil {
			return nil, errors.New("invalid master key ring")
		}
	} else {
		doc.Active = 1
		doc.Keys = []entry{{Version: 1, Key: new(string(trimmed))}}
	}
	if doc.Active < 1 || len(doc.Keys) < 1 || len(doc.Keys) > 32 {
		return nil, errors.New("invalid master key ring")
	}
	ring := &KeyRing{Active: doc.Active, aeads: make(map[int]cipher.AEAD, len(doc.Keys))}
	for _, entry := range doc.Keys {
		if ctx.Err() != nil || entry.Version < 1 || ring.aeads[entry.Version] != nil || (entry.Key == nil) == (entry.Wrapped == nil) {
			return nil, errors.New("invalid master key entry")
		}
		var key []byte
		var err error
		if entry.Wrapped != nil && entry.Wrapped.Validate() != nil {
			return nil, errors.New("invalid master key entry")
		}
		if entry.Key != nil {
			key, err = DecodeKey(*entry.Key)
		} else if unwrapper != nil {
			key, err = unwrapper.Unwrap(ctx, *entry.Wrapped)
		} else {
			err = errors.New("wrapped master key requires a workload identity unwrapper")
		}
		if errors.Is(err, store.ErrUnavailable) {
			clear(key)
			return nil, fmt.Errorf("unwrap master key version %d: %w", entry.Version, err)
		}
		if err != nil || len(key) != 32 {
			clear(key)
			return nil, errors.New("invalid master key entry")
		}
		block, cipherErr := aes.NewCipher(key)
		clear(key)
		if cipherErr != nil {
			return nil, errors.New("invalid master key entry")
		}
		gcm, gcmErr := cipher.NewGCM(block)
		if gcmErr != nil {
			return nil, errors.New("invalid master key entry")
		}
		ring.aeads[entry.Version] = gcm
	}
	if ring.aeads[ring.Active] == nil {
		return nil, errors.New("missing active master key")
	}
	return ring, nil
}
func (k *KeyRing) Has(version int) bool { return k.aeads[version] != nil }
func (k *KeyRing) aead(version int) (cipher.AEAD, error) {
	a := k.aeads[version]
	if a == nil {
		return nil, errors.New("required master key is missing")
	}
	return a, nil
}
func appendJSONString(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			encoded, _ := json.Marshal(s)
			return append(dst, encoded...)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}
func appendJSONTuple4(dst []byte, a, b, c, d string) []byte {
	dst = append(dst, '[')
	dst = appendJSONString(dst, a)
	dst = append(dst, ',')
	dst = appendJSONString(dst, b)
	dst = append(dst, ',')
	dst = appendJSONString(dst, c)
	dst = append(dst, ',')
	dst = appendJSONString(dst, d)
	return append(dst, ']')
}
func (k *KeyRing) Seal(installation string, purpose SealPurpose, id string, data []byte) ([]byte, error) {
	a, err := k.aead(k.Active)
	if err != nil {
		return nil, err
	}
	nonceSize := a.NonceSize()
	overhead := a.Overhead()
	maxData := math.MaxInt - nonceSize - overhead
	if len(data) > maxData {
		return nil, errors.New("secret payload too large")
	}
	out := make([]byte, nonceSize, nonceSize+min(len(data), maxData)+overhead)
	if _, err = rand.Read(out); err != nil {
		return nil, err
	}
	var aadBuf [192]byte
	return a.Seal(out, out, data, appendJSONTuple4(aadBuf[:0], "olp-secret-v1", installation, purpose.name, id)), nil
}
func (k *KeyRing) Open(installation string, purpose SealPurpose, id string, version int, data []byte) ([]byte, error) {
	a, err := k.aead(version)
	if err != nil {
		return nil, err
	}
	nonceSize := a.NonceSize()
	if len(data) < nonceSize+a.Overhead() {
		return nil, errors.New("invalid encrypted secret")
	}
	var aadBuf [192]byte
	out, err := a.Open(nil, data[:nonceSize], data[nonceSize:], appendJSONTuple4(aadBuf[:0], "olp-secret-v1", installation, purpose.name, id))
	if err != nil {
		return nil, errors.New("encrypted secret authentication failed")
	}
	return out, nil
}

type AuthKey struct {
	key          []byte
	installation string
	pool         sync.Pool
}

func (a *AuthKey) String() string { return "AuthKey([REDACTED])" }
func NewAuthKey(key []byte, installation string) *AuthKey {
	copied := append([]byte(nil), key...)
	auth := &AuthKey{key: copied, installation: installation}
	auth.pool.New = func() any {
		return hmac.New(sha256.New, copied)
	}
	return auth
}
func (a *AuthKey) Digest(purpose DigestPurpose, value string) []byte {
	var h hash.Hash
	if a.pool.New != nil {
		if pooled, ok := a.pool.Get().(hash.Hash); ok {
			h = pooled
			h.Reset()
			defer a.pool.Put(h)
		}
	}
	if h == nil {
		h = hmac.New(sha256.New, a.key)
	}
	var buf [256]byte
	payload := appendJSONTuple4(buf[:0], "olp-auth-v1", a.installation, purpose.name, value)
	_, _ = h.Write(payload)
	return h.Sum(make([]byte, 0, sha256.Size))
}

// DigestEndUser separates both the installation and project boundaries. A nil
// project names the installation's unassigned boundary, never a wildcard.
func DigestEndUser(auth *AuthKey, projectID *string, identifier string) string {
	value, _ := json.Marshal([]any{projectID, identifier})
	return hex.EncodeToString(auth.Digest(EndUserDigest, string(value)))
}

func DelegationPair(auth *AuthKey, project, key, agent string, member *string) string {
	if member == nil {
		pair, _ := json.Marshal([3]string{project, key, agent})
		return hex.EncodeToString(auth.Digest(DelegationPairDigest, string(pair)))
	}
	pair, _ := json.Marshal([4]string{project, "member", *member, agent})
	return hex.EncodeToString(auth.Digest(DelegationPairDigest, string(pair)))
}

func Token() string { return rand.Text() }
