package secrets

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"strings"

	"golang.org/x/crypto/argon2"
)

const passwordHashPrefix = "$argon2id$v=19$m=65536,t=3,p=2"

func encodePasswordHash(salt, digest []byte) string {
	return passwordHashPrefix + "$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(digest)
}

// Fixed, versioned parameters bound verification work even for a corrupt record.
func HashPassword(password string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	digest := argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
	return encodePasswordHash(salt, digest)
}

func DummyPasswordHash() string {
	salt := make([]byte, 16)
	digest := make([]byte, 32)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(digest)
	return encodePasswordHash(salt, digest)
}

func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || strings.Join(parts[:4], "$") != passwordHashPrefix || len(password) > 4096 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) != 16 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) != 32 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
	return subtle.ConstantTimeCompare(got, want) == 1
}
