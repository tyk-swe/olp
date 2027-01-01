package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
)

func TestConfigImportLiteLLMAndPlanFormat(t *testing.T) {
	t.Parallel()

	sampleYAML := "model_list:\n  - model_name: gpt-4o\n    litellm_params:\n      model: openai/gpt-4o\n      api_key: os.environ/OPENAI_API_KEY\ngeneral_settings:\n  master_key: sk-1234\n"
	translatedDoc := json.RawMessage(`{"api_version":"openllmproxy.dev/config/v2","pricing":null,"projects":[],"providers":[],"routes":[]}`)

	var importedYAML string
	var plannedDoc json.RawMessage

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/configuration/import/litellm":
			var req contract.LiteLLMImportRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode import request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			importedYAML = req.Yaml
			resp := map[string]any{
				"document": translatedDoc,
				"required_credentials": []map[string]any{
					{"credential_ref": "openai/primary", "provider": "openai", "source_env": "OPENAI_API_KEY", "inline_secret_stripped": false},
				},
				"warnings": []map[string]any{
					{"path": "general_settings.master_key", "code": "unsupported_key", "message": "general_settings.master_key is not imported; configure API keys in OpenLLMProxy."},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/v1/configuration/export":
			_, _ = io.WriteString(w, `{"digest":"dest-digest","document":{"api_version":"openllmproxy.dev/config/v2","pricing":null,"projects":[],"providers":[],"routes":[]}}`)
		case "/api/v1/configuration/plan":
			var req map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode plan request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			plannedDoc = req["document"]
			_, _ = io.WriteString(w, `{"digest":"plan-digest","actions":[],"blockers":[],"conflicts":[]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	yamlPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(yamlPath, []byte(sampleYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	env := func(key string) string {
		switch key {
		case "OLP_MANAGEMENT_URL":
			return server.URL
		case "OLP_MANAGEMENT_TOKEN":
			return "test-token"
		default:
			return ""
		}
	}

	t.Run("config import-litellm writes translated document and prints warnings", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runner := Runner{Getenv: env, Out: &out, Err: &errOut}
		if err := runner.Run(t.Context(), []string{"config", "import-litellm", "--file", yamlPath}); err != nil {
			t.Fatalf("import-litellm failed: %v", err)
		}
		if importedYAML != sampleYAML {
			t.Errorf("sent yaml = %q, want %q", importedYAML, sampleYAML)
		}
		if !strings.Contains(errOut.String(), "general_settings.master_key") {
			t.Errorf("stderr %q missing warning for general_settings.master_key", errOut.String())
		}
		if !strings.Contains(out.String(), `"openllmproxy.dev/config/v2"`) {
			t.Errorf("stdout %q missing translated api_version", out.String())
		}
	})

	t.Run("config plan --format litellm translates and plans", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runner := Runner{Getenv: env, Out: &out, Err: &errOut}
		if err := runner.Run(t.Context(), []string{"config", "plan", "--format", "litellm", "--file", yamlPath}); err != nil {
			t.Fatalf("plan --format litellm failed: %v", err)
		}
		if !strings.Contains(errOut.String(), "general_settings.master_key") {
			t.Errorf("stderr %q missing warning", errOut.String())
		}
		if len(plannedDoc) == 0 {
			t.Fatal("plan endpoint did not receive translated document")
		}
		var saved SavedPlan
		if err := json.Unmarshal(out.Bytes(), &saved); err != nil {
			t.Fatalf("unmarshal SavedPlan: %v", err)
		}
		if saved.Plan.Digest != "plan-digest" || saved.DestinationDigest != "dest-digest" {
			t.Errorf("unexpected SavedPlan: %+v", saved)
		}
	})

	t.Run("config plan rejects unknown format", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runner := Runner{Getenv: env, Out: &out, Err: &errOut}
		if err := runner.Run(t.Context(), []string{"config", "plan", "--format", "toml", "--file", yamlPath}); err == nil {
			t.Fatal("expected error for unknown --format")
		}
	})
}

func TestConfigImportPortkeyAndPlanFormat(t *testing.T) {
	t.Parallel()

	sampleJSON := `{"strategy":{"mode":"single"},"cache":{"mode":"semantic"},"targets":[{"provider":"openai","override_params":{"model":"gpt-4o"}}]}`
	translatedDoc := json.RawMessage(`{"api_version":"openllmproxy.dev/config/v2","pricing":null,"projects":[],"providers":[],"routes":[]}`)

	var importedJSON string
	var plannedDoc json.RawMessage

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/configuration/import/portkey":
			var req contract.PortkeyImportRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode import request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			importedJSON = req.Json
			resp := map[string]any{
				"document": translatedDoc,
				"required_credentials": []map[string]any{
					{"credential_ref": "openai/primary", "provider": "openai", "inline_secret_stripped": false},
				},
				"warnings": []map[string]any{
					{"path": "cache", "code": "unsupported_key", "message": "cache is not imported by OpenLLMProxy."},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/v1/configuration/export":
			_, _ = io.WriteString(w, `{"digest":"dest-digest","document":{"api_version":"openllmproxy.dev/config/v2","pricing":null,"projects":[],"providers":[],"routes":[]}}`)
		case "/api/v1/configuration/plan":
			var req map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode plan request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			plannedDoc = req["document"]
			_, _ = io.WriteString(w, `{"digest":"plan-digest","actions":[],"blockers":[],"conflicts":[]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	jsonPath := filepath.Join(t.TempDir(), "portkey.json")
	if err := os.WriteFile(jsonPath, []byte(sampleJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	env := func(key string) string {
		switch key {
		case "OLP_MANAGEMENT_URL":
			return server.URL
		case "OLP_MANAGEMENT_TOKEN":
			return "test-token"
		default:
			return ""
		}
	}

	t.Run("config import-portkey writes translated document and prints warnings", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runner := Runner{Getenv: env, Out: &out, Err: &errOut}
		if err := runner.Run(t.Context(), []string{"config", "import-portkey", "--file", jsonPath}); err != nil {
			t.Fatalf("import-portkey failed: %v", err)
		}
		if importedJSON != sampleJSON {
			t.Errorf("sent json = %q, want %q", importedJSON, sampleJSON)
		}
		if !strings.Contains(errOut.String(), "cache") {
			t.Errorf("stderr %q missing warning for cache", errOut.String())
		}
		if !strings.Contains(out.String(), `"openllmproxy.dev/config/v2"`) {
			t.Errorf("stdout %q missing translated api_version", out.String())
		}
	})

	t.Run("config plan --format portkey translates and plans", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runner := Runner{Getenv: env, Out: &out, Err: &errOut}
		if err := runner.Run(t.Context(), []string{"config", "plan", "--format", "portkey", "--file", jsonPath}); err != nil {
			t.Fatalf("plan --format portkey failed: %v", err)
		}
		if !strings.Contains(errOut.String(), "cache") {
			t.Errorf("stderr %q missing warning", errOut.String())
		}
		if len(plannedDoc) == 0 {
			t.Fatal("plan endpoint did not receive translated document")
		}
		var saved SavedPlan
		if err := json.Unmarshal(out.Bytes(), &saved); err != nil {
			t.Fatalf("unmarshal SavedPlan: %v", err)
		}
		if saved.Plan.Digest != "plan-digest" || saved.DestinationDigest != "dest-digest" {
			t.Errorf("unexpected SavedPlan: %+v", saved)
		}
	})
}

func TestConfigImportErrorsAndEdgeCases(t *testing.T) {
	t.Parallel()

	formats := []struct {
		name               string
		command            string
		endpoint           string
		missingFileErr     string
		sizeErr            error
		invalidResponseErr string
	}{
		{
			name:               "litellm",
			command:            "import-litellm",
			endpoint:           "/api/v1/configuration/import/litellm",
			missingFileErr:     "config import-litellm requires --file CONFIG.YAML",
			sizeErr:            errLargeYAMLInput,
			invalidResponseErr: "invalid LiteLLM translation response",
		},
		{
			name:               "portkey",
			command:            "import-portkey",
			endpoint:           "/api/v1/configuration/import/portkey",
			missingFileErr:     "config import-portkey requires --file CONFIG.JSON",
			sizeErr:            errLargeJSONInput,
			invalidResponseErr: "invalid Portkey translation response",
		},
	}

	for _, tc := range formats {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var responseBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.endpoint {
					t.Errorf("unexpected path %s, want %s", r.URL.Path, tc.endpoint)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, responseBody)
			}))
			defer server.Close()

			env := func(key string) string {
				switch key {
				case "OLP_MANAGEMENT_URL":
					return server.URL
				case "OLP_MANAGEMENT_TOKEN":
					return "test-token"
				default:
					return ""
				}
			}

			smallPath := filepath.Join(t.TempDir(), "input")
			if err := os.WriteFile(smallPath, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}

			oversizedPath := filepath.Join(t.TempDir(), "oversized")
			if err := os.WriteFile(oversizedPath, bytes.Repeat([]byte("a"), maxJSONInputBytes+1), 0o600); err != nil {
				t.Fatal(err)
			}

			t.Run("missing --file", func(t *testing.T) {
				var out, errOut bytes.Buffer
				runner := Runner{Getenv: env, Out: &out, Err: &errOut}
				err := runner.Run(t.Context(), []string{"config", tc.command})
				if err == nil || err.Error() != tc.missingFileErr {
					t.Fatalf("err = %v, want %q", err, tc.missingFileErr)
				}
			})

			t.Run("oversized input", func(t *testing.T) {
				var out, errOut bytes.Buffer
				runner := Runner{Getenv: env, Out: &out, Err: &errOut}
				err := runner.Run(t.Context(), []string{"config", tc.command, "--file", oversizedPath})
				if !errors.Is(err, tc.sizeErr) {
					t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.sizeErr)
				}
			})

			t.Run("empty document response", func(t *testing.T) {
				responseBody = `{}`
				var out, errOut bytes.Buffer
				runner := Runner{Getenv: env, Out: &out, Err: &errOut}
				err := runner.Run(t.Context(), []string{"config", tc.command, "--file", smallPath})
				if err == nil || err.Error() != tc.invalidResponseErr {
					t.Fatalf("err = %v, want %q", err, tc.invalidResponseErr)
				}
			})

			t.Run("invalid translation response", func(t *testing.T) {
				responseBody = `[]`
				var out, errOut bytes.Buffer
				runner := Runner{Getenv: env, Out: &out, Err: &errOut}
				err := runner.Run(t.Context(), []string{"config", tc.command, "--file", smallPath})
				if err == nil || err.Error() != tc.invalidResponseErr {
					t.Fatalf("err = %v, want %q", err, tc.invalidResponseErr)
				}
			})

			t.Run("nil stderr with warnings does not panic", func(t *testing.T) {
				responseBody = `{"document":{"api_version":"openllmproxy.dev/config/v2"},"warnings":[{"path":"cache","code":"unsupported_key","message":"ignored"}]}`
				var out bytes.Buffer
				runner := Runner{Getenv: env, Out: &out, Err: nil}
				if err := runner.Run(t.Context(), []string{"config", tc.command, "--file", smallPath}); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !strings.Contains(out.String(), `"openllmproxy.dev/config/v2"`) {
					t.Errorf("stdout %q missing translated document", out.String())
				}
			})
		})
	}
}
