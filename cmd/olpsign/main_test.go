package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/plugins/index"
)

func TestFormatAndCheck(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "index.json")
	canonical, err := index.Encode(&index.Index{APIVersion: index.APIVersion, PublishedAt: time.Unix(100, 0), Plugins: []index.Plugin{}})
	if err != nil {
		t.Fatal(err)
	}
	original := append([]byte(" "), canonical...)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	check := []string{"fmt", "-check", path}
	if err := run(check, io.Discard); err == nil {
		t.Fatal("check accepted noncanonical file")
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, original) {
		t.Fatal("check rewrote file", err)
	}
	var out bytes.Buffer
	if err := run([]string{"fmt", path}, &out); err != nil || !strings.Contains(out.String(), path) {
		t.Fatal(out.String(), err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, canonical) {
		t.Fatal("unexpected format", err)
	}
	if err := run(check, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestSigningAndVerification(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "document")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".sig", []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	var rings []signing.Keyring
	for _, id := range []string{"first", "second"} {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		ring, err := signing.NewKeyring(signing.Key{ID: id, Public: pub})
		if err != nil {
			t.Fatal(err)
		}
		rings = append(rings, ring)
		if err := signDocument(path, id, key, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	for _, ring := range rings {
		var out bytes.Buffer
		if err := verifyDocument(path, ring, &out); err != nil || !strings.Contains(out.String(), ring.IDs()[0]) {
			t.Error(out.String(), err)
		}
	}
	if err := run([]string{"verify", path}, io.Discard); !errors.Is(err, signing.ErrUnknownKey) {
		t.Errorf("untrusted signatures: %v", err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, ring := range rings {
		if err := verifyDocument(path, ring, io.Discard); !errors.Is(err, signing.ErrInvalidSignature) {
			t.Error(err)
		}
	}
}

func TestKeyGenerationAndMismatch(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := run([]string{"keygen"}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatal("expected two key lines")
	}
	_, public, _ := strings.Cut(lines[0], ": ")
	_, seed, _ := strings.Cut(lines[1], ": ")
	key, err := signing.ParseSeed(seed)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(public)
	if err != nil || !key.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(decoded)) {
		t.Fatal("generated key mismatch")
	}
	path := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(path, []byte(seed+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err = run([]string{"sign", "-key-id", signing.DevelopmentKeyID, "-seed-file", path, path}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "private half") || strings.Contains(err.Error(), seed) {
		t.Fatal("expected safe key mismatch")
	}
	if _, err := os.Stat(path + ".sig"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected signature")
	}
	for _, args := range [][]string{nil, {"unknown"}, {"sign"}, {"verify"}} {
		if err := run(args, io.Discard); err == nil {
			t.Error(args)
		}
	}
}

func TestEnvironmentSeed(t *testing.T) {
	t.Setenv("OLP_SIGNING_KEY", "  test\n")
	if seed, err := readSeed(""); seed != "test" || err != nil {
		t.Fatal("environment seed")
	}
	t.Setenv("OLP_SIGNING_KEY", " ")
	if _, err := readSeed(""); err == nil {
		t.Fatal("accepted empty seed")
	}
}
