package secrets

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPPrivateKeyPreservesSigningIdentityAndRejectsOtherMaterial(t *testing.T) {
	publicKey, privateKey, generationErr := ed25519.GenerateKey(rand.Reader)
	if generationErr != nil {
		t.Fatal(generationErr)
	}
	privateDER, encodingErr := x509.MarshalPKCS8PrivateKey(privateKey)
	if encodingErr != nil {
		t.Fatal(encodingErr)
	}
	material := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER})
	original := bytes.Clone(material)
	parsed, parsingErr := MCPPrivateKey(material)
	if parsingErr != nil {
		t.Fatal(parsingErr)
	}
	message := []byte("delegated tool identity")
	if !ed25519.Verify(publicKey, message, ed25519.Sign(parsed, message)) {
		t.Fatal("parsed key changed the signing identity")
	}
	if !bytes.Equal(material, original) {
		t.Fatal("parsing changed the caller's key material")
	}
	otherKey, otherGenerationErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if otherGenerationErr != nil {
		t.Fatal(otherGenerationErr)
	}
	otherDER, otherEncodingErr := x509.MarshalPKCS8PrivateKey(otherKey)
	if otherEncodingErr != nil {
		t.Fatal(otherEncodingErr)
	}
	for _, test := range []struct {
		name     string
		material []byte
	}{
		{name: "missing", material: nil},
		{name: "public key", material: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicKey})},
		{name: "invalid private key", material: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("invalid")})},
		{name: "different algorithm", material: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: otherDER})},
		{name: "multiple keys", material: bytes.Repeat(material, 2)},
		{name: "oversized", material: bytes.Repeat(material, 100)},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, err := MCPPrivateKey(test.material)
			if err == nil || len(key) != 0 {
				t.Fatal("invalid material produced a signing key")
			}
		})
	}
}

func ringJSON(active int, keys string) []byte {
	return fmt.Appendf(nil, `{"active_version":%d,"keys":[%s]}`, active, keys)
}

func keyEntry(version int, hexPair string) string {
	return fmt.Sprintf(`{"version":%d,"key":%q}`, version, strings.Repeat(hexPair, 32))
}

func TestDecodeKeyAcceptsHexAndBase64(t *testing.T) {
	raw := strings.Repeat("ff", 32)
	decoded, err := DecodeKey(raw)
	if err != nil || hex.EncodeToString(decoded) != raw {
		t.Fatalf("hex key: %v", err)
	}
	encoded := base64.StdEncoding.EncodeToString(decoded)
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		roundTrip, err := DecodeKey(encoding.EncodeToString(decoded))
		if err != nil || !bytes.Equal(roundTrip, decoded) {
			t.Fatalf("base64 key: %v", err)
		}
	}
	for _, bad := range []string{"", "ab", raw + "00", encoded[:len(encoded)-2], strings.Repeat("zz", 32)} {
		if _, err := DecodeKey(bad); err == nil {
			t.Fatalf("decoded invalid key %q", bad)
		}
	}
}

func TestReadFileEnforcesContentLimits(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	got, err := ReadFile(write("ok", "  secret-value \n", 0o600))
	if err != nil || string(got) != "secret-value" {
		t.Fatalf("valid secret file: %q, %v", got, err)
	}
	for name, path := range map[string]string{
		"missing":     filepath.Join(dir, "absent"),
		"empty":       write("empty", "  \n", 0o600),
		"oversized":   write("big", strings.Repeat("x", 65537), 0o600),
		"a directory": dir,
	} {
		if _, err := ReadFile(path); err == nil {
			t.Fatalf("read %s secret file without error", name)
		}
	}
}

func TestReadBootstrapTokenFollowsProjectedSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "token")
	if err := os.WriteFile(target, []byte(strings.Repeat("a", 64)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "token-link")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if token, ok := ReadBootstrapToken(path); !ok || token != strings.Repeat("a", 64) {
		t.Fatal("failed to read a bootstrap token through a final-component symlink")
	}
}

func TestParseRingRejectsInvalidDocuments(t *testing.T) {
	documents := map[string][]byte{
		"not json":          []byte(`{`),
		"trailing data":     append(ringJSON(1, keyEntry(1, "01")), ' ', '{', '}'),
		"no keys":           ringJSON(1, ""),
		"missing active":    ringJSON(2, keyEntry(1, "01")),
		"duplicate version": ringJSON(1, keyEntry(1, "01")+","+keyEntry(1, "02")),
		"version zero":      ringJSON(1, keyEntry(0, "01")),
		"short key":         []byte(`{"active_version":1,"keys":[{"version":1,"key":"abcd"}]}`),
		"no key material":   []byte(`{"active_version":1,"keys":[{"version":1}]}`),
	}
	for name, document := range documents {
		if _, err := ParseRingWithUnwrapper(context.Background(), document, nil); err == nil {
			t.Fatalf("parsed %s ring without error", name)
		}
	}
}

func TestRingOpensCiphertextFromRetiredKeyVersion(t *testing.T) {
	old, err := ParseRingWithUnwrapper(t.Context(), []byte(strings.Repeat("01", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := old.Seal("install-a", ProviderCredential, "record-1", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	doc := fmt.Appendf(nil, `{"notes":"rotated","active_version":2,"keys":[%s,%s]}`, keyEntry(1, "01"), keyEntry(2, "02"))
	rotated, err := ParseRingWithUnwrapper(t.Context(), doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rotated.Has(1) || !rotated.Has(2) || rotated.Has(3) {
		t.Fatal("ring reports the wrong key versions")
	}
	opened, err := rotated.Open("install-a", ProviderCredential, "record-1", 1, sealed)
	if err != nil || string(opened) != "payload" {
		t.Fatalf("retired-version ciphertext: %q, %v", opened, err)
	}
	if _, err := rotated.Open("install-a", ProviderCredential, "record-1", 2, sealed); err == nil {
		t.Fatal("version 1 ciphertext opened under version 2")
	}
	fresh, err := rotated.Seal("install-a", ProviderCredential, "record-1", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rotated.Open("install-a", ProviderCredential, "record-1", 1, fresh); err == nil {
		t.Fatal("active-version ciphertext opened under retired version")
	}
	if _, err := rotated.Open("install-a", ProviderCredential, "record-1", 99, sealed); err == nil {
		t.Fatal("ciphertext opened under a version the ring does not hold")
	}
	if _, err := rotated.Open("install-a", ProviderCredential, "record-1", 1, []byte("short")); err == nil {
		t.Fatal("truncated ciphertext opened")
	}
}

func TestDigestAndAADMatchJSONMarshalByteForByte(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	inputs := []string{
		"",
		"olp_abc123_secretXYZ",
		`quote"and\slash`,
		"<tag>&value",
		"ctrl\x00\n\t\x1f",
		"unicode-日本語-\u2028-\u2029",
		string([]byte{0xff, 0xfe}),
	}
	for _, installation := range []string{"install-1", "inst<1>&\"x"} {
		auth := NewAuthKey(key, installation)
		for _, value := range inputs {
			h := hmac.New(sha256.New, key)
			expectedPayload, _ := json.Marshal([]string{"olp-auth-v1", installation, APIKeyDigest.name, value})
			h.Write(expectedPayload)
			want := h.Sum(nil)
			got := auth.Digest(APIKeyDigest, value)
			if !bytes.Equal(got, want) {
				t.Fatalf("Digest(%q, %q) mismatch", installation, value)
			}
			var aadBuf [192]byte
			gotAAD := appendJSONTuple4(aadBuf[:0], "olp-secret-v1", installation, ProviderCredential.name, value)
			wantAAD, _ := json.Marshal([]string{"olp-secret-v1", installation, ProviderCredential.name, value})
			if !bytes.Equal(gotAAD, wantAAD) {
				t.Fatalf("AAD(%q, %q) = %q, want %q", installation, value, gotAAD, wantAAD)
			}
		}
	}
}
