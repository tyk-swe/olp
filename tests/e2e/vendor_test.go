//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func newVendor(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(vendor.Handler())
	t.Cleanup(server.Close)
	return server
}

// activeProvider creates a provider against the fixture vendor and takes it
// through probe, certification and activation.
func (s *service) activeProvider(owner *harness.Caller, name, endpoint string, projectID string) map[string]any {
	s.T.Helper()
	return s.activeProviderWithModelFacts(owner, name, endpoint, projectID, "openai", nil)
}

func (s *service) activeProviderWithModelFacts(owner *harness.Caller, name, endpoint, projectID, surface string, facts map[string]any) map[string]any {
	s.T.Helper()
	configuration := map[string]any{"kind": "openai_compatible", "auth_mode": "api_key", "profile_id": "compatible-chat", "profile_revision": "1", "endpoint": endpoint + "/v1"}
	if facts != nil {
		configuration["options"] = map[string]any{"models": map[string]any{vendor.Model: facts}}
	}
	provider := s.Want(owner, "POST", "/api/v1/providers", map[string]any{
		"name":          name,
		"configuration": configuration,
		"credential":    vendor.Secret,
		"model":         vendor.Model,
		"project_id":    projectID,
	}, harness.Idempotent(), http.StatusCreated)
	path := "/api/v1/providers/" + provider["id"].(string)
	probe := s.Want(owner, "POST", path+"/probe", nil, harness.ETag(provider), http.StatusOK)
	if probe["succeeded"] != true {
		s.T.Fatalf("probe failed: %v", probe)
	}
	models := s.Want(owner, "GET", path+"/models", nil, nil, http.StatusOK)["items"].([]any)
	modelID := ""
	for _, item := range models {
		model := item.(map[string]any)
		if model["upstream_model"] == vendor.Model {
			modelID = model["id"].(string)
		}
	}
	if modelID == "" {
		s.T.Fatalf("probe did not discover %s: %v", vendor.Model, models)
	}
	detail := s.Want(owner, "GET", path, nil, nil, http.StatusOK)
	detail = s.Want(owner, "PATCH", path+"/models/"+modelID, map[string]any{
		"enabled": true,
		"capabilities": []any{
			map[string]any{"operation": "generation", "surface": surface, "mode": "unary"},
			map[string]any{"operation": "generation", "surface": surface, "mode": "streaming"},
		},
	}, harness.ETag(detail), http.StatusOK)
	certified := s.Want(owner, "POST", path+"/models/"+modelID+"/certify", nil, harness.ETag(detail), http.StatusOK)
	if certified["status"] != "certified" {
		s.T.Fatalf("certification failed: %v", certified)
	}
	detail = s.Want(owner, "GET", path, nil, nil, http.StatusOK)
	s.Want(owner, "POST", path+"/activate", nil, harness.Idempotent(harness.ETag(detail)), http.StatusOK)
	return provider
}

// publishedRoute drafts and activates a route onto provider, returning the
// activation response.
func (s *service) publishedRoute(owner *harness.Caller, slug string, provider map[string]any, projectID string) (map[string]any, map[string]any) {
	s.T.Helper()
	draft := s.Want(owner, "POST", "/api/v1/route-drafts", map[string]any{
		"slug": slug, "operations": []string{"generation"}, "overall_timeout_ms": 5000, "max_attempts": 1, "fidelity": map[string]any{"mode": "transformed"},
		"targets":    []any{map[string]any{"provider_id": provider["id"], "provider_model": vendor.Model, "priority": 0, "weight": 1, "timeout_ms": 2000}},
		"project_id": projectID,
	}, harness.Idempotent(), http.StatusCreated)
	activated := s.Want(owner, "POST", "/api/v1/route-drafts/"+draft["id"].(string)+"/activate", nil, harness.Idempotent(harness.ETag(draft)), http.StatusOK)
	return draft, activated
}

func uniqueName(prefix string) string { return prefix + "-" + uuid.NewString()[:8] }

func TestCompatibleProviderServesAnthropicToolResult(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	project := text(s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": "translated"}, harness.Idempotent(), http.StatusCreated), "id")

	var lastChat atomic.Pointer[bytes.Buffer]
	handler := vendor.Handler()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(r.Body); err != nil {
				t.Error(err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(buf.Bytes()))
			lastChat.Store(&buf)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	provider := s.activeProviderWithModelFacts(owner, "translated", upstream.URL, project, "anthropic", nil)
	slug := uniqueName("translated")
	s.publishedRoute(owner, slug, provider, project)
	key := s.Want(owner, "POST", "/api/v1/api-keys", map[string]any{"name": "translated", "scopes": []string{"inference"}, "project_id": project}, harness.Idempotent(), http.StatusCreated)
	consumer := &harness.Caller{Token: text(key, "secret")}
	for _, stream := range []bool{false, true} {
		request := map[string]any{
			"model": slug, "stream": stream, "max_tokens": 32,
			"system":   []any{map[string]any{"type": "text", "text": "Help read files", "cache_control": map[string]string{"type": "ephemeral"}}},
			"metadata": map[string]string{"user_id": "local-id"},
			"messages": []any{
				map[string]any{"role": "user", "content": "Read the file"},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "read-1", "name": "read", "input": map[string]string{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "read-1", "content": "File missing", "is_error": true}}},
			},
		}
		s.Eventually("Messages on a transformed route", 20*time.Second, func() (bool, string) {
			status, raw := s.Do(consumer, "POST", "/anthropic/v1/messages", request, map[string]string{"anthropic-version": "2023-06-01"})
			if status != http.StatusOK {
				return false, describe(status, raw)
			}
			if stream {
				if !bytes.Contains(raw, []byte("event: message_stop")) || !bytes.Contains(raw, []byte(vendor.Answer)) {
					t.Fatalf("Messages stream: %s", raw)
				}
			} else {
				var reply struct {
					Type    string
					Content []struct{ Text string }
				}
				if err := json.Unmarshal(raw, &reply); err != nil || reply.Type != "message" || len(reply.Content) != 1 || reply.Content[0].Text != vendor.Answer {
					t.Fatalf("Messages reply: %s", raw)
				}
			}
			return true, ""
		})
		var chat struct {
			Stream   bool
			Messages []struct {
				Role       string
				Content    json.RawMessage
				ToolCallID string `json:"tool_call_id"`
			}
		}
		body := lastChat.Load()
		if body == nil {
			t.Fatal("vendor received no Chat request")
		}
		if err := json.Unmarshal(body.Bytes(), &chat); err != nil {
			t.Fatal(err)
		}
		if chat.Stream != stream || len(chat.Messages) == 0 || bytes.Contains(body.Bytes(), []byte("local-id")) || bytes.Contains(body.Bytes(), []byte("cache_control")) {
			t.Fatalf("translated Chat request: %s", body)
		}
		result := chat.Messages[len(chat.Messages)-1]
		if result.Role != "tool" || result.ToolCallID != "read-1" || string(result.Content) != `"File missing"` {
			t.Fatalf("translated tool result: %s", body)
		}
	}
}
