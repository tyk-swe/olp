package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/management"
)

func TestClientEnvReadsCRLFTokenWhenSourced(t *testing.T) {
	t.Parallel()
	const token = "fixture-token"
	key := filepath.Join(t.TempDir(), "client's token")
	if err := os.WriteFile(key, []byte("\r\n  "+token+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	runner := Runner{Out: &out}
	if err := runner.Run(t.Context(), []string{"client-env", "openai", "--url", "http://olp:8080", "--key-file", key}); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "sh")
	command.Stdin = strings.NewReader(out.String() + "\nprintf '%s' \"$OPENAI_API_KEY\"\n")
	value, err := command.Output()
	if err != nil || string(value) != token {
		t.Fatalf("sourced token = %q, error = %v", value, err)
	}
}

func TestHelpFlagsAcrossCLIEntrypoints(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "client-env --help", args: []string{"client-env", "--help"}, want: []string{"usage: olp client-env", "claude-code", "llamaindex"}},
		{name: "client-env help", args: []string{"client-env", "help"}, want: []string{"usage: olp client-env"}},
		{name: "client-env -h", args: []string{"client-env", "-h"}, want: []string{"usage: olp client-env"}},
		{name: "client-env after client", args: []string{"client-env", "openai", "--help"}, want: []string{"usage: olp client-env"}},
		{name: "management group -h", args: []string{"keys", "-h"}, want: []string{"usage: olp GROUP COMMAND", "create_api_key"}},
		{name: "code-setup -h", args: []string{"code-setup", "-h"}, want: []string{"usage: olp code-setup preview"}},
		{name: "config help lists external bindings, required apply key and output", args: []string{"config", "help"}, want: []string{"--external-bindings-file FILE", "config apply --plan-file PLAN --idempotency-key KEY", "[--output FILE]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			runner := Runner{Getenv: func(string) string { return "" }, Out: &out, Err: &errOut}
			if err := runner.Run(t.Context(), tc.args); err != nil {
				t.Fatalf("Run(%v) error = %v", tc.args, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("Run(%v) stdout %q missing %q", tc.args, out.String(), want)
				}
			}
		})
	}
}

func TestConfigPlanAndApplyNormalizeTrailingSlashInManagementURL(t *testing.T) {
	t.Parallel()
	var applied bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/configuration/export":
			_, _ = w.Write([]byte(`{"digest":"dest-digest","document":{"version":"openllmproxy.dev/config/v2"}}`))
		case "/api/v1/configuration/plan":
			_, _ = w.Write([]byte(`{"digest":"plan-digest","actions":[],"conflicts":[],"blockers":[]}`))
		case "/api/v1/configuration/apply":
			applied = true
			_, _ = w.Write([]byte(`{"digest":"plan-digest","applied":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	docFile := filepath.Join(dir, "config.json")
	planFile := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(tokenFile, []byte("olpm_test_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docFile, []byte(`{"version":"openllmproxy.dev/config/v2"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	planRunner := Runner{
		Getenv: func(name string) string {
			return map[string]string{
				"OLP_MANAGEMENT_URL":        server.URL + "/",
				"OLP_MANAGEMENT_TOKEN_FILE": tokenFile,
			}[name]
		},
		Out: &bytes.Buffer{},
		Err: &bytes.Buffer{},
	}
	if err := planRunner.Run(t.Context(), []string{"config", "plan", "--file", docFile, "--output", planFile}); err != nil {
		t.Fatalf("config plan failed: %v", err)
	}

	applyRunner := Runner{
		Getenv: func(name string) string {
			return map[string]string{
				"OLP_MANAGEMENT_URL":        server.URL,
				"OLP_MANAGEMENT_TOKEN_FILE": tokenFile,
			}[name]
		},
		Out: &bytes.Buffer{},
		Err: &bytes.Buffer{},
	}
	if err := applyRunner.Run(t.Context(), []string{"config", "apply", "--plan-file", planFile, "--idempotency-key", "apply-1"}); err != nil {
		t.Fatalf("config apply failed with normalized origin: %v", err)
	}
	if !applied {
		t.Fatal("config apply did not call apply endpoint")
	}

	rawPlan, err := os.ReadFile(planFile)
	if err != nil {
		t.Fatal(err)
	}
	var saved SavedPlan
	if err := json.Unmarshal(rawPlan, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 {
		t.Fatalf("saved plan version = %d, want 1", saved.Version)
	}
	if strings.HasSuffix(saved.Destination, "/") {
		t.Fatalf("saved destination %q kept trailing slash", saved.Destination)
	}
}

func TestClientEnvRejectsRemovedLegacyAliases(t *testing.T) {
	t.Parallel()
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("olp_test_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	runner := Runner{Out: &out}
	if err := runner.Run(t.Context(), []string{"client-env", "openai-agents", "--url", "http://127.0.0.1:8080", "--key-file", key}); err != nil {
		t.Fatalf("openai-agents failed: %v", err)
	}
	if !strings.Contains(out.String(), "@openai/agents") {
		t.Fatalf("openai-agents output = %q", out.String())
	}
	for _, alias := range []string{"agents", "ai-sdk", "llamaindex-ts"} {
		out.Reset()
		if err := runner.Run(t.Context(), []string{"client-env", alias, "--url", "http://127.0.0.1:8080", "--key-file", key}); err == nil {
			t.Errorf("legacy alias %q unexpectedly succeeded", alias)
		}
	}
}

func TestManagementBodyAndCredentials(t *testing.T) {
	t.Parallel()
	const body = `{"name":"test"}`
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := management.NewClient("http://olp:8080", path); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want string
		file string
		args []string
	}{
		{"inline", "", []string{"--body", body}},
		{"file", path, []string{"--body-file", "-"}},
		{"--flag", path, []string{"--token=--flag", "--body=" + body}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != body || r.Header.Get("Authorization") != "Bearer "+tc.want {
					t.Error("unexpected body or credential")
				}
				_, _ = io.WriteString(w, "{}")
			}))
			defer server.Close()
			env := map[string]string{"OLP_MANAGEMENT_TOKEN": "inline", "OLP_MANAGEMENT_TOKEN_FILE": tc.file}
			runner := Runner{Getenv: func(k string) string { return env[k] }, In: strings.NewReader(body), Out: io.Discard}
			args := []string{"projects", "create", "--url", server.URL, "--idempotency-key", "test"}
			if err := runner.Run(t.Context(), append(args, tc.args...)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAllPagesWithPipedToken(t *testing.T) {
	t.Parallel()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if _, err := io.WriteString(writer, "piped\n"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/dev/fd/%d", reader.Fd())
	if _, err := os.Stat(path); err != nil {
		t.Skip("file descriptor paths unavailable")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer piped" {
			t.Error("missing piped credential")
		}
		if r.URL.Query().Get("cursor") == "next" {
			_, _ = io.WriteString(w, `{"items":[{"id":2}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"id":1}],"next_cursor":"next"}`)
	}))
	defer server.Close()
	env := map[string]string{"OLP_MANAGEMENT_URL": server.URL, "OLP_MANAGEMENT_TOKEN_FILE": path}
	var out bytes.Buffer
	runner := Runner{Getenv: func(k string) string { return env[k] }, Out: &out}
	if err := runner.Run(t.Context(), []string{"projects", "list", "--all-pages"}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != `{"items":[{"id":1},{"id":2}]}` {
		t.Fatalf("unexpected pages %s", out.String())
	}
}
