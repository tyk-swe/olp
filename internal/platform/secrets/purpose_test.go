package secrets

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestDigestPurposesSeparateDomains(t *testing.T) {
	key := NewAuthKey(bytes.Repeat([]byte{7}, 32), "install-a")
	declared := declaredDigestPurposes(t)
	seen := map[string]DigestPurpose{}
	for _, purpose := range declared {
		digest := key.Digest(purpose, "token-value")
		if again := key.Digest(purpose, "token-value"); !bytes.Equal(again, digest) {
			t.Fatalf("%s digest is not stable across calls", purpose)
		}
		if other, dup := seen[string(digest)]; dup {
			t.Fatalf("%s and %s produce the same digest for one value", purpose, other)
		}
		seen[string(digest)] = purpose
		if changed := key.Digest(purpose, "other-value"); bytes.Equal(changed, digest) {
			t.Fatalf("%s digest ignores the value", purpose)
		}
	}
	otherInstall := NewAuthKey(bytes.Repeat([]byte{7}, 32), "install-b")
	for _, purpose := range declared {
		if bytes.Equal(otherInstall.Digest(purpose, "token-value"), key.Digest(purpose, "token-value")) {
			t.Fatalf("%s digest ignores the installation", purpose)
		}
	}
	var names []string
	for _, purpose := range declared {
		names = append(names, purpose.String())
	}
	for _, purpose := range SealPurposes() {
		names = append(names, purpose.String())
	}
	slices.Sort(names)
	if len(slices.Compact(names)) != len(declared)+len(SealPurposes()) {
		t.Fatal("purpose names must be unique")
	}
}

func TestSealPurposesBindCiphertext(t *testing.T) {
	ring, err := ParseRingWithUnwrapper(context.Background(), []byte(fmt.Sprintf(`{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32))), nil)
	if err != nil {
		t.Fatal(err)
	}
	purposes := SealPurposes()
	for i, purpose := range purposes {
		other := purposes[(i+1)%len(purposes)]
		sealed, err := ring.Seal("install-a", purpose, "record-1", []byte("payload"))
		if err != nil {
			t.Fatalf("seal for %s: %v", purpose, err)
		}
		opened, err := ring.Open("install-a", purpose, "record-1", ring.Active, sealed)
		if err != nil || string(opened) != "payload" {
			t.Fatalf("open for %s: %v, %q", purpose, err, opened)
		}
		for name, attempt := range map[string]func() ([]byte, error){
			"other purpose":      func() ([]byte, error) { return ring.Open("install-a", other, "record-1", ring.Active, sealed) },
			"other installation": func() ([]byte, error) { return ring.Open("install-b", purpose, "record-1", ring.Active, sealed) },
			"other record":       func() ([]byte, error) { return ring.Open("install-a", purpose, "record-2", ring.Active, sealed) },
		} {
			if _, err := attempt(); err == nil {
				t.Fatalf("%s ciphertext opened under %s", purpose, name)
			}
		}
		tampered := slices.Clone(sealed)
		tampered[len(tampered)-1] ^= 1
		if _, err := ring.Open("install-a", purpose, "record-1", ring.Active, tampered); err == nil {
			t.Fatalf("%s tampered ciphertext opened", purpose)
		}
		if parsed, ok := ParseSealPurpose(purpose.String()); !ok || parsed != purpose {
			t.Fatalf("stored name of %s does not parse back", purpose)
		}
		if value, err := purpose.Value(); err != nil || value != purpose.String() {
			t.Fatalf("%s binds as %v, want its stored name", purpose, value)
		}
	}
	if _, ok := ParseSealPurpose("unknown"); ok {
		t.Fatal("parsed an unknown purpose")
	}
}

// declaredDigestPurposes reads every purpose out of the package source, so a
// new one is checked without being listed here. Only this package can build a
// DigestPurpose, which makes its files the complete set.
func declaredDigestPurposes(t *testing.T) []DigestPurpose {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var purposes []DigestPurpose
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if kind, ok := literal.Type.(*ast.Ident); !ok || kind.Name != "DigestPurpose" {
				return true
			}
			if len(literal.Elts) != 1 {
				t.Fatalf("%s declares a digest purpose without a name", path)
			}
			value, ok := literal.Elts[0].(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s declares a digest purpose whose name is not a string literal", path)
			}
			name, err := strconv.Unquote(value.Value)
			if err != nil {
				t.Fatal(err)
			}
			purposes = append(purposes, DigestPurpose{name})
			return true
		})
	}
	if len(purposes) == 0 {
		t.Fatal("found no digest purposes")
	}
	return purposes
}
