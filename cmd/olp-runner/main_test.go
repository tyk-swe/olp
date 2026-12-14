package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
)

func TestHelp(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"registry", "--help"}, {"stage", "--help"}, {"pair", "--help"}, {"login", "--help"}, {"serve", "--help"}} {
		if err := run(t.Context(), args); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestPairApprovalAndPrivacy(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "snapshot")
	path := filepath.Join(base, "account")
	m := protocol.Manifest{Providers: []string{"local"}, Permissions: sandbox.Permissions{Origins: []string{"https://example.org"}}}
	raw := json.RawMessage("{ \"public\": true }\n")
	var out bytes.Buffer
	create := func(approval string) error {
		request := pairRequest{dir: dir, path: path, provider: "local", placement: protocol.Paired, options: raw}
		return request.create(t.Context(), &out, m, approval)
	}
	before := protocol.Manifest{Providers: m.Providers}
	if create(before.Digest()) == nil {
		t.Fatal("accepted approval for different permissions")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || out.Len() != 0 {
		t.Fatal("unapproved account was created or printed")
	}
	if err := create(m.Digest()); err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(filepath.Join(path, "token"))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := hex.DecodeString(string(token))
	if err != nil || len(decoded) != 32 || bytes.Contains(out.Bytes(), token) {
		t.Fatal("invalid or exposed token")
	}
	var pairing protocol.Pairing
	if json.Unmarshal(out.Bytes(), &pairing) != nil || !pairing.Matches(m) || pairing.Fingerprint != protocol.Digest(token) || pairing.SettingsDigest != protocol.Digest(raw) {
		t.Fatal("public pairing does not bind approved account")
	}
	for _, name := range []string{"token", "account.json", "options.json"} {
		info, err := os.Stat(filepath.Join(path, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s is not private", name)
		}
	}
	if create(m.Digest()) == nil {
		t.Fatal("overwrote existing account")
	}
	first, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := first.Close(); err != nil {
			t.Error(err)
		}
	}()
	if other, err := lock(path); err == nil {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("allowed simultaneous access")
	}
}

func TestAccountOutsideGrants(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "snapshot")
	path := filepath.Join(root, "account")
	if err := separate(dir, path, sandbox.Permissions{Files: []string{root}}); err == nil {
		t.Fatal("file grant would expose the account")
	}
	if err := separate(dir, filepath.Join(dir, "runtime", "private"), sandbox.Permissions{}); err == nil {
		t.Fatal("allowed account in mounted runtime")
	}
}

func TestRuntimeVerification(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bun := filepath.Join(t.TempDir(), "bun")
	models := filepath.Join(dir, "models.json")
	host := filepath.Join(dir, "host.js")
	pins := []asset{{"host.js", protocol.Digest([]byte("original"))}}
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest := func() string {
		t.Helper()
		sum, err := runtimeDigest(dir, bun, pins)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	write(host, "original")
	write(models, "{}")
	write(bun, "first")
	initial := digest()
	write(models, `{"changed":true}`)
	changed := digest()
	if changed == initial {
		t.Fatal("ignored models change")
	}
	write(bun, "second")
	if changed == digest() {
		t.Fatal("ignored binary change")
	}
	write(host, "replacement")
	if _, err := runtimeDigest(dir, bun, pins); err == nil {
		t.Fatal("accepted unpinned runtime")
	}
}

func TestDownloadVerifiesBytes(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte("payload")); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	good := asset{server.URL, protocol.Digest([]byte("payload"))}
	if data, err := good.download(t.Context()); err != nil || string(data) != "payload" {
		t.Fatal("verified download failed")
	}
	bad := asset{server.URL, protocol.Digest(nil)}
	if data, err := bad.download(t.Context()); err == nil || len(data) != 0 {
		t.Fatal("returned unverified bytes")
	}
}

func TestServerEndpoint(t *testing.T) {
	t.Parallel()
	for server, want := range map[string]string{"https://example.org/": "wss://example.org", "http://[::1]:8080": "ws://[::1]:8080", "https://example.org/base": "wss://example.org/base"} {
		if got, err := endpoint(server); err != nil || got != want+protocol.ConnectPath {
			t.Errorf("%s produced %q, %v", server, got, err)
		}
	}
	for _, server := range []string{"http://example.org", "https://user@example.org", "https://example.org?query", "https://example.org#fragment"} {
		if _, err := endpoint(server); err == nil {
			t.Errorf("accepted %q", server)
		}
	}
}

func TestStageDependencyFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"test","dependencies":{"private-name":"file:private-path"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bun"), []byte("#!/bin/sh\necho "+bunVersion+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	err := stage(t.Context(), []string{"--source", dir, "--dir", filepath.Join(t.TempDir(), "stage")})
	if err == nil || !strings.Contains(err.Error(), "dependencies") || strings.Contains(err.Error(), "private") {
		t.Fatalf("expected safe dependency error, got %v", err)
	}
}
