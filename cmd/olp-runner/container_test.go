package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/link"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func stagedRunner(t *testing.T) (containerRunner, completion) {
	t.Helper()
	pkg, bin := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo ` + bunVersion + `; exit 0; fi
[ -z "$OLP_STAGE_TOKEN$OLP_RUNNER_TOKEN" ] || exit 1
read -r init || exit 1
echo '{"id":1,"result":{"plugins":[{"spec":"demo","provides":["p"]}]}}'
read -r next || exit 1
case "$next" in
 *setProviderOptions*) [ "$HTTPS_PROXY" = "http://proxy" ] || exit 1
 echo '{"id":2,"result":null}'
 read -r next || exit 1
 id=3;;
 *) [ -z "$HTTP_PROXY$HTTPS_PROXY" ] || exit 1
 id=2;;
esac
echo '{"id":'$id',"result":[{"id":"p","api":"https://api.example.org/v1"}]}'
read -r done
`
	for path, data := range map[string]string{filepath.Join(bin, "bun"): script, filepath.Join(bin, "host.js"): "pinned", filepath.Join(pkg, "package.json"): `{"name":"demo","version":"1"}`, filepath.Join(pkg, "index.js"): `fetch("https://static.example.org/a")`} {
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("OLP_RUNNER_RUNTIME_DIR", bin)
	t.Setenv("HTTPS_PROXY", "http://proxy")
	upload, _, err := bundles.Pack(t.Context(), pkg)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan completion, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("missing stage token")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /upload":
			_, _ = w.Write(upload)
		case "POST /code-runners/v1/stage-jobs/job/complete":
			var result completion
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			results <- result
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("OLP_STAGE_URL", server.URL)
	t.Setenv("OLP_STAGE_JOB_ID", "job")
	t.Setenv("OLP_STAGE_TOKEN", "secret")
	t.Setenv("OLP_STAGE_UPLOAD_URL", server.URL+"/upload")
	t.Setenv("OLP_STAGE_PI", "false")
	c := containerRunner{work: t.TempDir(), state: t.TempDir(), pins: []asset{{"host.js", protocol.Digest([]byte("pinned"))}}}
	if err := c.stage(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-results:
		if result.Manifest == nil || result.Manifest.Validate() != nil || len(result.SuggestedOrigins) != 2 || result.SuggestedOrigins[0].Origin != "https://api.example.org" || result.SuggestedOrigins[1].Origin != "https://static.example.org" || len(result.Bundle) == 0 || result.Logs == "" {
			t.Fatalf("invalid stage result %v %v", result.Manifest, result.SuggestedOrigins)
		}
		return c, result
	default:
		t.Fatal("no completion")
		return c, completion{}
	}
}

func TestContainerStageFailure(t *testing.T) {
	results := make(chan completion, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c completion
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Error(err)
		}
		results <- c
	}))
	defer server.Close()
	t.Setenv("OLP_STAGE_URL", server.URL)
	t.Setenv("OLP_STAGE_JOB_ID", "job")
	t.Setenv("OLP_STAGE_TOKEN", "secret")
	t.Setenv("OLP_STAGE_UPLOAD_URL", "")
	t.Setenv("OLP_STAGE_SOURCE", "https://secret@invalid")
	if err := run(t.Context(), []string{"container-stage"}); err == nil {
		t.Fatal("invalid source accepted")
	}
	select {
	case result := <-results:
		if result.ErrorDetail == "" || result.Logs == "" || len(result.Logs) > 4096 || strings.Contains(result.ErrorDetail+result.Logs, "secret") || result.Manifest != nil || len(result.Bundle) != 0 {
			t.Fatal("unsafe failure result")
		}
	default:
		t.Fatal("no failure callback")
	}
}

func TestContainerStageReportsPackageReason(t *testing.T) {
	bin, pkg := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "bun"), []byte("#!/bin/sh\necho "+bunVersion+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	upload, _, err := bundles.Pack(t.Context(), pkg)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan completion, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(upload)
			return
		}
		var result completion
		if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
			t.Error(err)
		}
		results <- result
	}))
	defer server.Close()
	t.Setenv("OLP_STAGE_URL", server.URL)
	t.Setenv("OLP_STAGE_JOB_ID", "job")
	t.Setenv("OLP_STAGE_TOKEN", "secret")
	t.Setenv("OLP_STAGE_UPLOAD_URL", server.URL+"/upload")
	t.Setenv("OLP_STAGE_PI", "false")
	if err := (containerRunner{work: t.TempDir()}).stage(t.Context()); err == nil {
		t.Fatal("malformed package accepted")
	}
	select {
	case result := <-results:
		if !strings.Contains(result.ErrorDetail, "invalid package.json") || !strings.Contains(result.Logs, "invalid package.json") {
			t.Fatalf("stage failure = %q, logs %q", result.ErrorDetail, result.Logs)
		}
	default:
		t.Fatal("no failure callback")
	}
}

func TestContainerStageAndServe(t *testing.T) {
	c, result := stagedRunner(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	digest := protocol.Digest(result.Bundle)
	peers := make(chan *link.Peer, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer runner" || r.Method != "GET" {
			t.Error("invalid runner request")
		}
		switch r.URL.Path {
		case "/code-runners/v1/bundles/" + digest, "/code-runners/v1/bundles/" + protocol.Digest(nil):
			_, _ = w.Write(result.Bundle)
		case protocol.ConnectPath:
			peer, err := link.Accept(ctx, w, r)
			if err != nil {
				t.Error(err)
				return
			}
			peers <- peer
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("OLP_SERVER_URL", server.URL)
	t.Setenv("OLP_RUNNER_TOKEN", "runner")
	t.Setenv("OLP_BUILD_DIGEST", result.Manifest.Digest())
	t.Setenv("OLP_PROVIDER", "p")
	t.Setenv("OLP_OPTIONS_JSON", `{"fast":true}`)
	t.Setenv("OLP_BUNDLE_DIGEST", protocol.Digest(nil))
	if err := c.serve(ctx); err == nil || !strings.Contains(err.Error(), "bundle digest mismatch") {
		t.Fatalf("digest check %v", err)
	}
	t.Setenv("OLP_BUNDLE_DIGEST", digest)
	stopped := make(chan error, 1)
	go func() { stopped <- c.serve(ctx) }()
	select {
	case peer := <-peers:
		defer func() { _ = peer.Close() }()
		in := protocol.Initialize{Pairing: protocol.Pairing{Placement: protocol.Managed, BuildDigest: result.Manifest.Digest(), Provider: "p", Fingerprint: protocol.Digest([]byte("runner")), SettingsDigest: protocol.Digest([]byte(`{"fast":true}`))}, State: []byte("seed")}
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, "POST", "http://runner/initialize", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := peer.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out protocol.Snapshot
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil || string(out.State) != "seed" {
			t.Fatalf("initialize returned %d %q", resp.StatusCode, out.State)
		}
		cancel()
		if err := <-stopped; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case err := <-stopped:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestConnectRedemption(t *testing.T) {
	c, result := stagedRunner(t)
	token := strings.Repeat("a", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /code-runners/v1/connect-tokens/redeem":
			var in struct{ Code string }
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				t.Error("invalid redemption body")
				return
			}
			reply := redemption{
				AllowedOrigins: []string{"https://approved.example.org"}, Manifest: *result.Manifest, Provider: "p", RunnerToken: token,
				BundleURL: "/download", BundleDigest: protocol.Digest(result.Bundle),
			}
			switch in.Code {
			case "expired":
				w.WriteHeader(http.StatusGone)
				return
			case "changed":
				reply.Manifest.Permissions.Origins = []string{"https://different.example.org"}
			case "decline":
				reply.BundleDigest = ""
			case "once":
			default:
				t.Error("invalid redemption")
			}
			if err := json.NewEncoder(w).Encode(reply); err != nil {
				t.Error(err)
			}
		case "GET /download":
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("missing runner token")
			}
			_, _ = w.Write(result.Bundle)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	base := t.TempDir()
	if err := run(t.Context(), []string{"connect", "--server", server.URL, "--code", "expired", "--dir", base}); err == nil || !strings.Contains(err.Error(), "410") {
		t.Fatalf("expired token %v", err)
	}
	if _, err := setupAccount(t.Context(), server.URL, "changed", base, c.pins, func(protocol.Manifest, []string) error {
		t.Fatal("prompted for a bundle with different permissions")
		return nil
	}); err == nil {
		t.Fatal("accepted a different build")
	}
	denied := errors.New("declined")
	if _, err := setupAccount(t.Context(), server.URL, "decline", base, c.pins, func(protocol.Manifest, []string) error { return denied }); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatal("unapproved account retained")
	}
	approvals := 0
	path, err := setupAccount(t.Context(), server.URL, "once", base, c.pins, func(m protocol.Manifest, origins []string) error {
		approvals++
		if len(origins) != 1 || origins[0] != "https://approved.example.org" || m.Digest() != result.Manifest.Digest() {
			t.Fatal("wrong manifest")
		}
		return nil
	})
	if err != nil || approvals != 1 {
		t.Fatalf("approval %d %v", approvals, err)
	}
	cfg, _, err := loadAccount(t.Context(), path, c.pins)
	if err != nil || !cfg.Pairing.Matches(*result.Manifest) || len(cfg.Sandbox.Permissions.Origins) != 1 || cfg.Sandbox.Permissions.Origins[0] != "https://approved.example.org" {
		t.Fatal("approved origins not applied", err)
	}
	for _, dir := range []string{path, filepath.Dir(path)} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
			t.Fatal("account is not private")
		}
	}
	data, err := os.ReadFile(filepath.Join(path, "account.json"))
	var a account
	if err != nil || json.Unmarshal(data, &a) != nil || a.Pairing.Placement != protocol.Paired || !a.Pairing.Matches(*result.Manifest) || a.Pairing.Fingerprint != protocol.Digest([]byte(token)) {
		t.Fatal("wrong account")
	}
	saved, err := os.ReadFile(filepath.Join(path, "token"))
	if err != nil || string(saved) != token {
		t.Fatal("missing runner token")
	}
}

func TestMain(m *testing.M) {
	if os.Args[0] == "npm" || os.Args[0] == "git" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestStageToolsReceiveOnlyProxies(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HTTP_PROXY", "http://stage")
	t.Setenv("HTTPS_PROXY", "http://secure")
	t.Setenv("OLP_STAGE_TOKEN", "private")
	for _, name := range []string{"node", "git", "npm"} {
		script := `#!/bin/sh
[ "$HTTP_PROXY" = http://stage ] && [ "$HTTPS_PROXY" = http://secure ] && [ -z "$OLP_STAGE_TOKEN" ] && echo ok > "` + filepath.Join(bin, name+".log") + `"
exit 1
`
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, source := range map[string]string{"npm": "npm:demo", "git": "git+https://repo.example.org/demo#main"} {
		dir := t.TempDir()
		if _, err := stagePackage(t.Context(), filepath.Join(dir, "stage"), source, false); err == nil {
			t.Fatal("unexpected package")
		}
		if _, err := os.Stat(filepath.Join(bin, name+".log")); err != nil {
			t.Fatalf("%s did not receive the staging proxies", name)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 || os.Getenv("PATH") != bin {
			t.Fatal("staging credentials or tools left behind")
		}
	}
}
