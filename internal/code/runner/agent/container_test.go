package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
)

func TestContainerDiagnostics(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	logs := diagnostics{out: &out}
	for _, chunk := range []string{"request failed: Bear", "er private\nAuthorization: private\n", "api_key=private\n", "http://runner:private@proxy\n", "provider offline\n"} {
		_, _ = io.WriteString(&logs, chunk)
	}
	if strings.Contains(out.String(), "private") || !strings.Contains(out.String(), "request failed") || !strings.Contains(out.String(), "provider offline") {
		t.Fatal("missing or unredacted diagnostics")
	}
}

func TestContainerHost(t *testing.T) {
	if os.Getenv("FAKE_BUN") != "1" {
		return
	}
	if os.Getenv("HOME") != "/state" || os.Getenv("PATH") != "/usr/local/bin:/bin" || os.Getenv("LANG") != "C.UTF-8" || os.Getenv("OLP_RUNNER_TOKEN") != "" {
		os.Exit(2)
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err == nil {
		_ = unix.Close(fd)
		if os.Getenv("HTTP_PROXY") != "proxy" || os.Getenv("HTTPS_PROXY") != "secure" || os.Getenv("NO_PROXY") != "local" {
			os.Exit(3)
		}
	} else if !errors.Is(err, unix.EPERM) || os.Getenv("HTTP_PROXY")+os.Getenv("HTTPS_PROXY")+os.Getenv("NO_PROXY") != "" {
		os.Exit(4)
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		var req struct {
			ID     int
			Method string
			Params struct {
				Plugins                                    []plugin
				PiPath, ModelsDevPath, AuthPath, Directory string
			}
		}
		if json.Unmarshal(lines.Bytes(), &req) != nil {
			os.Exit(5)
		}
		switch req.Method {
		case "init":
			p := req.Params
			cwd, _ := os.Getwd()
			if len(p.Plugins) != 1 || p.Plugins[0].Target != filepath.Join(cwd, "plugin") || p.PiPath != filepath.Join(cwd, "pi.js") || p.ModelsDevPath != filepath.Join(cwd, "models.json") || p.AuthPath != filepath.Join(p.Directory, "auth.json") || filepath.Dir(p.Directory) != cwd {
				os.Exit(6)
			}
			if err == nil {
				data, readErr := os.ReadFile(p.AuthPath)
				if readErr != nil || string(data) != "seed" || os.WriteFile(p.AuthPath, []byte("saved"), 0600) != nil {
					os.Exit(7)
				}
			}
			fmt.Printf(`{"id":%d,"result":{"plugins":[{"spec":"demo","provides":["p","q"]}]}}`+"\n", req.ID)
		case "providers":
			fmt.Printf(`{"id":%d,"result":[{"id":"p","api":"https://example.org","models":[{"id":"m","url":"https://custom.example.org/v1"}]},{"id":"q","models":[{"id":"other","npm":"@ai-sdk/openai"}]}]}`+"\n", req.ID)
		}
	}
	os.Exit(0)
}

func TestContainerInspectionAndManagedHost(t *testing.T) {
	t.Setenv("OLP_RUNNER_TOKEN", "secret")
	t.Setenv("HTTPS_PROXY", "inherited")
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bun := filepath.Join(dir, "bun")
	script := `#!/bin/sh
[ "$#" = 3 ] && [ "$1" = --no-install ] && [ "$2" = --no-env-file ] && [ "$3" = "$PWD/host.js" ] || exit 1
export FAKE_BUN=1
exec "` + executable + `" -test.run=^TestContainerHost$
`
	if err := os.WriteFile(bun, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Spec:      "demo",
		Pairing:   protocol.Pairing{Provider: "p", Placement: protocol.Managed, SettingsDigest: protocol.Digest([]byte("{}"))},
		Sandbox:   sandbox.Config{Bun: bun, Runtime: dir, Plugin: filepath.Join(dir, "plugin"), State: dir},
		Container: &Container{HTTPProxy: "proxy", HTTPSProxy: "secure", NoProxy: "local"},
	}
	providers, endpoints, err := InspectDetails(t.Context(), cfg)
	_, _, fallback := route("q", Model{NPM: "@ai-sdk/openai"})
	if err != nil || !slices.Equal(providers, []string{"p", "q"}) || len(endpoints) != 2 || endpoints[0].API != "https://example.org" || !slices.Equal(endpoints[0].ModelURLs, []string{"https://custom.example.org/v1"}) || fallback == "" || !slices.Equal(endpoints[1].ModelURLs, []string{fallback}) {
		t.Fatalf("inspection %v %v %v", providers, endpoints, err)
	}
	a, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Initialize(t.Context(), protocol.Initialize{Pairing: cfg.Pairing, State: []byte("seed")})
	if closeErr := a.Close(); err != nil || closeErr != nil || string(out.State) != "saved" {
		t.Fatalf("managed state %q, %v, %v", out.State, err, closeErr)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "bun" {
		t.Fatalf("state left behind %v %v", entries, err)
	}
}

func TestContainerRestoresAccountAfterTokenRotation(t *testing.T) {
	t.Parallel()
	p := Provider{ID: "provider", SignedIn: true, accountRef: []byte("account")}
	container := &Container{RunnerID: "runner"}
	first := Agent{cfg: Config{Container: container, Pairing: protocol.Pairing{Placement: protocol.Managed, Fingerprint: "first"}}}
	id, err := first.bindIdentity(p)
	if err != nil {
		t.Fatal(err)
	}
	next := Agent{identity: id, cfg: Config{Container: container, Pairing: protocol.Pairing{Placement: protocol.Managed, Fingerprint: "second"}}}
	if !next.verifyIdentity(p) {
		t.Fatal("rotating the connection token changed the account")
	}
	if next.verifyIdentity(Provider{ID: p.ID, SignedIn: true, accountRef: []byte("other")}) {
		t.Fatal("accepted different account")
	}
}
