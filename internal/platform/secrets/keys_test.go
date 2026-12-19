package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
