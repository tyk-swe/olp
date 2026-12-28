package kernel

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/fixtures"
)

func TestGeminiStreamGenerateContentAltFraming(t *testing.T) {
	t.Parallel()
	geminiSSE, err := fixtures.Files.ReadFile("streams/gemini-generate-content.sse")
	if err != nil {
		t.Fatal(err)
	}
	const reqBody = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`

	newGeminiHarness := func(t *testing.T) *harness {
		t.Helper()
		return strictHarness(t, func(snapshot *routing.Snapshot) {
			for id, provider := range snapshot.Providers {
				provider.Kind = connectors.KindGemini
				provider.ProfileID = "gemini-generation"
				provider.ProfileRevision = connectors.ProfileRevision
				provider.VendorID = ""
				provider.Capabilities = []routing.Capability{{
					Model:     provider.Capabilities[0].Model,
					Operation: "generation",
					Surface:   "gemini",
					Mode:      "streaming",
				}}
				snapshot.Providers[id] = provider
			}
		})
	}

	t.Run("native Gemini v1 and v1beta default and alt=json return JSON array while alt=sse returns SSE", func(t *testing.T) {
		t.Parallel()
		h := newGeminiHarness(t)
		var upstreamQueries []string
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			upstreamQueries = append(upstreamQueries, r.URL.RawQuery)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write(geminiSSE)
		})

		for _, prefix := range []string{"/gemini/v1", "/gemini/v1beta"} {
			for _, suffix := range []string{"", "?alt=json"} {
				path := prefix + "/models/" + routeSlug + ":streamGenerateContent" + suffix
				resp := h.do(t.Context(), http.MethodPost, path, fullKey, []byte(reqBody), nil)
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("POST %s status = %d body = %s", path, resp.StatusCode, raw)
				}
				if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
					t.Fatalf("POST %s Content-Type = %q, want application/json; charset=utf-8", path, ct)
				}
				if strings.Contains(string(raw), "data:") {
					t.Fatalf("POST %s leaked SSE data prefix: %s", path, raw)
				}
				var chunks []map[string]any
				if err := json.Unmarshal(raw, &chunks); err != nil {
					t.Fatalf("POST %s invalid JSON array %q: %v", path, raw, err)
				}
				if len(chunks) == 0 {
					t.Fatalf("POST %s expected non-empty chunks", path)
				}
				if _, ok := chunks[0]["candidates"]; !ok {
					t.Fatalf("POST %s first chunk missing candidates: %v", path, chunks[0])
				}
			}

			ssePath := prefix + "/models/" + routeSlug + ":streamGenerateContent?alt=sse"
			resp := h.do(t.Context(), http.MethodPost, ssePath, fullKey, []byte(reqBody), nil)
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("POST %s status = %d body = %s", ssePath, resp.StatusCode, raw)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream; charset=utf-8" {
				t.Fatalf("POST %s Content-Type = %q, want text/event-stream; charset=utf-8", ssePath, ct)
			}
			if !strings.HasPrefix(string(raw), "data: ") {
				t.Fatalf("POST %s expected SSE data frame, got %q", ssePath, raw)
			}
		}

		for i, q := range upstreamQueries {
			if q != "alt=sse" {
				t.Fatalf("upstream call %d query = %q, want alt=sse", i, q)
			}
		}
	})

	t.Run("invalid or duplicate alt returns 400 in Gemini error format without invoking upstream", func(t *testing.T) {
		t.Parallel()
		h := newGeminiHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
			t.Error("upstream must not be invoked for invalid alt")
			w.WriteHeader(http.StatusInternalServerError)
		})
		for _, badQuery := range []string{"?alt=xml", "?alt=", "?alt=proto", "?alt=sse&alt=json"} {
			path := "/gemini/v1beta/models/" + routeSlug + ":streamGenerateContent" + badQuery
			resp := h.do(t.Context(), http.MethodPost, path, fullKey, []byte(reqBody), nil)
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("POST %s status = %d body = %s, want 400", path, resp.StatusCode, raw)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("POST %s invalid JSON error %q: %v", path, raw, err)
			}
			errObj, ok := got["error"].(map[string]any)
			if !ok || errObj["code"] != float64(http.StatusBadRequest) || errObj["status"] != "INVALID_ARGUMENT" {
				t.Fatalf("POST %s unexpected Gemini error envelope: %v", path, got)
			}
		}
		if got := h.mock.count("a"); got != 0 {
			t.Fatalf("upstream count = %d, want 0", got)
		}
	})

	t.Run("cross-provider Gemini ingress to OpenAI upstream returns JSON array when alt omitted or json", func(t *testing.T) {
		t.Parallel()
		h := strictHarness(t, func(snapshot *routing.Snapshot) {
			route := snapshot.Routes[routeSlug]
			route.Fidelity = routing.RouteFidelity{Mode: routing.FidelityTransformed}
			snapshot.Routes[routeSlug] = route
			for id, provider := range snapshot.Providers {
				provider.Capabilities = append(provider.Capabilities, routing.Capability{
					Model:     provider.Capabilities[0].Model,
					Operation: "generation",
					Surface:   "gemini",
					Mode:      "streaming",
				})
				snapshot.Providers[id] = provider
			}
		})
		openAISSE := strings.Join([]string{
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello "},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`,
			"",
			`data: [DONE]`,
			"",
			"",
		}, "\n")
		h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(openAISSE))
		})
		for _, suffix := range []string{"", "?alt=json"} {
			path := "/gemini/v1beta/models/" + routeSlug + ":streamGenerateContent" + suffix
			resp := h.do(t.Context(), http.MethodPost, path, fullKey, []byte(reqBody), nil)
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("POST %s status = %d body = %s", path, resp.StatusCode, raw)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
				t.Fatalf("POST %s Content-Type = %q, want application/json; charset=utf-8", path, ct)
			}
			var chunks []map[string]any
			if err := json.Unmarshal(raw, &chunks); err != nil {
				t.Fatalf("POST %s invalid JSON array %q: %v", path, raw, err)
			}
			if len(chunks) == 0 {
				t.Fatalf("POST %s expected non-empty translated chunks", path)
			}
		}
	})

	t.Run("committed mid-stream failure in JSON-array mode never emits SSE data framing", func(t *testing.T) {
		t.Parallel()
		h := newGeminiHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			// Emit one partial chunk without finishReason so stream_gemini reports truncation after commit.
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}]}\n\n"))
		})
		path := "/gemini/v1beta/models/" + routeSlug + ":streamGenerateContent"
		resp := h.do(t.Context(), http.MethodPost, path, fullKey, []byte(reqBody), nil)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d body = %s, want 200", resp.StatusCode, raw)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want application/json; charset=utf-8", ct)
		}
		if strings.Contains(string(raw), "data:") {
			t.Fatalf("committed JSON-array failure leaked SSE data prefix: %s", raw)
		}
		var items []map[string]any
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("invalid JSON array on mid-stream failure %q: %v", raw, err)
		}
		if len(items) != 2 {
			t.Fatalf("expected 2 elements (chunk + error), got %d: %s", len(items), raw)
		}
		if _, ok := items[1]["error"].(map[string]any); !ok {
			t.Fatalf("expected Gemini error object as final element, got %v", items[1])
		}
	})

	t.Run("response cache serves alt=sse, alt=json, and omitted alt with matching framing", func(t *testing.T) {
		t.Parallel()
		h, _ := enableTestCache(t, newGeminiHarness(t))
		h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write(geminiSSE)
		})

		cases := []struct {
			suffix    string
			wantCT    string
			jsonArray bool
		}{
			{"?alt=sse", "text/event-stream; charset=utf-8", false},
			{"", "application/json; charset=utf-8", true},
			{"?alt=json", "application/json; charset=utf-8", true},
		}
		for _, tc := range cases {
			path := "/gemini/v1beta/models/" + routeSlug + ":streamGenerateContent" + tc.suffix
			var first []byte
			for i := range 2 {
				resp := h.do(t.Context(), http.MethodPost, path, fullKey, []byte(reqBody), nil)
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				wantCache := "miss"
				if i == 1 {
					wantCache = "hit"
				}
				if resp.StatusCode != http.StatusOK || resp.Header.Get("X-OLP-Cache") != wantCache {
					t.Fatalf("%s attempt %d: status=%d cache=%s body=%s", path, i, resp.StatusCode, resp.Header.Get("X-OLP-Cache"), raw)
				}
				if ct := resp.Header.Get("Content-Type"); ct != tc.wantCT {
					t.Fatalf("%s attempt %d: Content-Type=%q, want %q", path, i, ct, tc.wantCT)
				}
				if tc.jsonArray {
					if strings.Contains(string(raw), "data:") {
						t.Fatalf("%s attempt %d: leaked SSE data prefix: %s", path, i, raw)
					}
					var chunks []map[string]any
					if err := json.Unmarshal(raw, &chunks); err != nil {
						t.Fatalf("%s attempt %d: invalid JSON array %q: %v", path, i, raw, err)
					}
				} else if !strings.HasPrefix(string(raw), "data: ") {
					t.Fatalf("%s attempt %d: expected SSE frame, got %q", path, i, raw)
				}
				if i == 0 {
					first = raw
				} else if string(first) != string(raw) {
					t.Fatalf("%s replay mismatch:\nfirst: %s\nsecond: %s", path, first, raw)
				}
			}
		}
	})
}
