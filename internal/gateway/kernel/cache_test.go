package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/connectors"
	cachepolicy "github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
	"github.com/tyk-swe/olp/tests/fixtures"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// streamedItem is the output item the streaming-only upstream completes.
func streamedItem(text string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + fmt.Sprintf("%q", text) + `,"annotations":[]}]}`
}

// streamedEvents is a Responses stream that delivers its output item only in
// response.output_item.done and leaves the terminal response's output empty.
func streamedEvents(text string) []string {
	return []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"` + modelA + `","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":` + fmt.Sprintf("%q", text) + `}`,
		`{"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":` + streamedItem(text) + `}`,
		`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_1","object":"response","status":"completed","model":"` + modelA + `","output":[],"usage":{"input_tokens":4,"output_tokens":6,"total_tokens":10}}}`,
	}
}

const benchChat = `{"id":"chatcmpl-bench","object":"chat.completion","created":1800000000,"model":"gpt-bench","choices":[{"index":0,"message":{"role":"assistant","content":"The capital of France is Paris, a city on the Seine known for its museums, its cafes and the tower that carries the name of its engineer."},"finish_reason":"stop"}],"usage":{"prompt_tokens":24,"completion_tokens":31,"total_tokens":55}}`

type cacheMemory struct {
	mu        sync.Mutex
	values    map[string]string
	fail      bool
	failWrite bool
	commands  int
}

func (*cacheMemory) Search(context.Context, ...string) ([]coordination.SearchDocument, error) {
	return nil, cache.ErrUnavailable
}

func (m *cacheMemory) Do(_ context.Context, a ...string) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commands++
	if m.fail || m.failWrite && a[0] == "EVAL" && a[2] == "1" {
		return nil, errors.New("offline")
	}
	switch a[0] {
	case "SET":
		m.values[a[1]] = a[2]
		return "OK", nil
	case "HGET":
		v, ok := m.values[a[1]]
		if !ok {
			return nil, nil
		}
		return v, nil
	case "EVAL":
		if a[2] != "1" {
			n, err := strconv.Atoi(a[2])
			if err != nil {
				return nil, err
			}
			v := []string{}
			for i := range n {
				if m.values[a[3+i]] == "" {
					m.values[a[3+i]] = a[3+n+i]
				}
				v = append(v, m.values[a[3+i]])
			}
			base := 3 + 2*n
			key := a[base] + ":" + strings.Join(v, ":")
			bucket := a[base+1] + ":" + strings.Join(v, ":")
			value := ""
			if a[base+2] == "1" {
				value = m.values[key]
			}
			reply := []any{key, bucket, value}
			for _, generation := range v {
				reply = append(reply, generation)
			}
			return reply, nil
		}
		m.values[a[3]] = a[4]
		return int64(1), nil
	}
	return nil, errors.New("unsupported")
}
func cacheHarness(t *testing.T) (*harness, *cacheMemory) {
	t.Helper()
	return enableTestCache(t, newHarness(t, Config{}))
}
func enableTestCache(t *testing.T, h *harness) (*harness, *cacheMemory) {
	t.Helper()
	m := &cacheMemory{values: map[string]string{}}
	keys, err := secrets.ParseRingWithUnwrapper(context.Background(), []byte(`{"active_version":1,"keys":[{"version":1,"key":"`+strings.Repeat("1", 64)+`"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	h.gateway.Settle.cache = respcache.New(&cache.Store{Client: m, Keys: keys, Auth: secrets.NewAuthKey(bytes.Repeat([]byte{2}, 32), "test"), Installation: "test"})
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		r := s.Routes[routeSlug]
		r.Cache = &cachepolicy.Policy{Mode: "exact"}
		s.Routes[routeSlug] = r
	})
	return h, m
}

func TestCacheAdmissionReportsARealAnthropicResetTime(t *testing.T) {
	requestWindowEnd := time.Date(2026, time.March, 10, 12, 1, 0, 0, time.UTC)
	tokenWindowEnd := requestWindowEnd.Add(time.Minute)
	requests := limits.RateState{RequestLimit: 10, RequestRemaining: 9, ResetAt: requestWindowEnd}
	for _, test := range []struct {
		name   string
		tokens limits.RateState
		want   time.Time
	}{
		{"no token lease", limits.RateState{}, requestWindowEnd},
		{"token lease", limits.RateState{TokenLimit: 100, TokenRemaining: 50, ResetAt: tokenWindowEnd}, tokenWindowEnd},
	} {
		t.Run(test.name, func(t *testing.T) {
			var (
				buf  fault.HeaderBuffer
				list fault.HeaderList
			)
			headers := http.Header{}
			list.Apply(headers, list.Rate(buf[:0], "anthropic", withCacheRequestAllowance(test.tokens, requests), 0))
			if got := headers.Get("Anthropic-Ratelimit-Requests-Limit"); got != "10" {
				t.Fatalf("request limit header = %q", got)
			}
			if got := headers.Get("Anthropic-Ratelimit-Requests-Reset"); got != test.want.Format(time.RFC3339) {
				t.Fatalf("request reset header = %q, want %s", got, test.want.Format(time.RFC3339))
			}
		})
	}
}

func TestResponseCacheSeparatesGeminiReasoningVisibility(t *testing.T) {
	h, _ := enableTestCache(t, newHarness(t, Config{}))
	h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
		for id, provider := range snapshot.Providers {
			model := modelA
			if provider.Name == "b" {
				model = modelB
			}
			provider.Capabilities = append(provider.Capabilities, routing.Capability{Model: model, Operation: "generation", Surface: "gemini", Mode: "unary"})
			snapshot.Providers[id] = provider
		}
		route := snapshot.Routes[routeSlug]
		route.MaxAttempts = 1
		snapshot.Routes[routeSlug] = route
	})
	h.mock.set("a", status(200, `{"id":"chatcmpl_reasoning","object":"chat.completion","created":0,"model":"model-a","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"answer","reasoning_content":"plan"}}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`))
	request := func(visible bool) (string, string) {
		thinking := `"thinkingConfig":{"includeThoughts":false}`
		if visible {
			thinking = `"thinkingConfig":{"includeThoughts":true}`
		}
		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{` + thinking + `}}`)
		resp := h.do(t.Context(), http.MethodPost, "/gemini/v1beta/models/"+routeSlug+":generateContent", fullKey, body, nil)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
		}
		return resp.Header.Get("X-OLP-Cache"), string(raw)
	}
	cache, visible := request(true)
	if cache != "miss" || !strings.Contains(visible, `"thought":true`) {
		t.Fatalf("visible first response cache=%q body=%s", cache, visible)
	}
	cache, hidden := request(false)
	if cache != "miss" || strings.Contains(hidden, "plan") || strings.Contains(hidden, `"thought":true`) || !strings.Contains(hidden, "answer") {
		t.Fatalf("hidden response reused visible reasoning cache=%q body=%s", cache, hidden)
	}
	if calls := h.mock.count("a"); calls != 2 {
		t.Fatalf("upstream calls=%d, want separate visible and hidden cache entries", calls)
	}
}

func TestResponseCacheUnaryReplayControlsAndOutage(t *testing.T) {
	h, m := cacheHarness(t)
	h.rt.mu.Lock()
	key := h.rt.keys[fullKey]
	key.Policy.ResponseMetadata = true
	h.rt.keys[fullKey] = key
	h.rt.mu.Unlock()
	var first string
	for i, tc := range []struct {
		name, prompt, control, result string
		reason                        usage.CacheLookupReason
		calls                         int
		failRead, failWrite           bool
	}{
		{"healthy empty cache", "hello", "", "miss", "", 1, false, false},
		{"replay", "hello", "", "hit", "", 0, false, false},
		{"refresh", "hello", "no-cache", "miss", usage.CacheLookupRefresh, 1, false, false},
		{"opt out takes precedence over refresh", "hello", "no-store,no-cache", "bypass", usage.CacheLookupNoStore, 1, false, false},
		{"lookup failure", "hello", "", "bypass", usage.CacheLookupUnavailable, 1, true, false},
		{"begin refresh failure", "hello", "no-cache", "bypass", usage.CacheLookupUnavailable, 1, true, false},
		{"write failure still reports an ordinary miss", "another prompt", "", "miss", "", 1, false, true},
		{"write failure preserves the refresh reason", "hello", "no-cache", "miss", usage.CacheLookupRefresh, 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.mu.Lock()
			m.fail, m.failWrite = tc.failRead, tc.failWrite
			m.mu.Unlock()
			body := []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}]}`, routeSlug, tc.prompt))
			before := h.mock.count("a") + h.mock.count("b")
			r := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, body, map[string]string{"X-OLP-Cache": tc.control})
			defer func() { _ = r.Body.Close() }()
			b, err := io.ReadAll(r.Body)
			if err != nil || r.StatusCode != http.StatusOK || r.Header.Get("X-OLP-Cache") != tc.result {
				t.Fatalf("status=%d cache=%q body=%s read error=%v", r.StatusCode, r.Header.Get("X-OLP-Cache"), b, err)
			}
			ev := h.sink.await(t, i+1)[i]
			accounting, err := events.UsageEvent(ev)
			if err != nil || accounting == nil || accounting.CacheResult != tc.result || accounting.CacheLookupReason != tc.reason {
				t.Fatalf("unexpected cache accounting result=%q reason=%q, error=%v", ev.CacheResult, ev.CacheLookupReason, err)
			}
			if calls := h.mock.count("a") + h.mock.count("b") - before; calls != tc.calls {
				t.Fatalf("provider dispatches=%d want=%d", calls, tc.calls)
			}
			if i == 0 {
				first = string(b)
			}
			if tc.result == "hit" {
				if string(b) != first || r.Header.Get("X-OLP-Cost") != "0" || r.Header.Get("X-OLP-Attempts") != "0" {
					t.Fatalf("incorrect replay: headers=%v body=%s", r.Header, b)
				}
				if len(ev.Attempts) != 1 || ev.Attempts[0].Class != "cache_hit" || ev.Attempts[0].Cache == nil {
					t.Fatalf("cache accounting %#v", ev.Attempts)
				}
			}
		})
	}
}

func TestOverlapObservationCountsAdmittedCacheHits(t *testing.T) {
	const oldKey = "olp_dummy_old"
	const oldLookup = "dummy"
	before := time.Now().UTC()
	var clock atomic.Int64
	clock.Store(before.UnixNano())
	type observation struct {
		key, lookup string
		at          time.Time
	}
	observations := make(chan observation, 4)
	observe := func(id string, overlap authority.SecretOverlap, at time.Time) {
		observations <- observation{key: id, lookup: overlap.LookupID, at: at}
	}
	h, _ := enableTestCache(t, newHarness(t, Config{}, Options{
		Now:            func() time.Time { return time.Unix(0, clock.Load()).UTC() },
		ObserveOverlap: observe,
	}))

	h.rt.mu.Lock()
	current := h.rt.keys[fullKey]
	h.rt.keys[oldKey] = current
	previous := h.rt.keys[oldKey]
	previous.SecretOverlap = &authority.SecretOverlap{LookupID: oldLookup, ExpiresAt: before.Add(time.Hour)}
	h.rt.keys[oldKey] = previous
	h.rt.mu.Unlock()

	for _, tc := range []struct {
		key   string
		model string
		code  int
	}{
		{fullKey, routeSlug, http.StatusOK},
		{"olp_dummy_wrong", routeSlug, http.StatusUnauthorized},
		{oldKey, "not-published", http.StatusNotFound},
	} {
		resp, _ := h.chat(tc.key, nil, fmt.Sprintf(`,"model":%q`, tc.model))
		if resp.StatusCode != tc.code {
			t.Fatalf("status = %d, want %d", resp.StatusCode, tc.code)
		}
	}
	select {
	case got := <-observations:
		t.Fatalf("recorded an observation without admitted overlap use: %+v", got)
	default:
	}
	observedAt := before.Add(time.Second)
	clock.Store(observedAt.UnixNano())
	resp, _ := h.chat(oldKey, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-OLP-Cache") != "hit" {
		t.Fatalf("overlap request did not serve from cache: %d %q", resp.StatusCode, resp.Header.Get("X-OLP-Cache"))
	}
	select {
	case got := <-observations:
		if got.key != h.keyID || got.lookup != oldLookup || !got.at.Equal(observedAt) {
			t.Fatalf("unexpected observation: %+v", got)
		}
	default:
		t.Fatal("admitted cache hit did not record overlap use")
	}
}

func TestResponseCacheReplayDoesNotMirror(t *testing.T) {
	t.Parallel()
	h, _ := cacheHarness(t)
	h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
		route := snapshot.Routes[routeSlug]
		route.Targets = slices.Clone(route.Targets)
		route.Targets[1].Shadow = &routing.Shadow{SampleRate: 1}
		snapshot.Routes[routeSlug] = route
	})
	for _, want := range []string{"miss", "hit"} {
		response, body := h.chat(fullKey, nil)
		if response.StatusCode != http.StatusOK || response.Header.Get("X-OLP-Cache") != want {
			t.Fatalf("cache = %q, want %q, status = %d, body = %v", response.Header.Get("X-OLP-Cache"), want, response.StatusCode, body)
		}
	}
	if err := h.gateway.Services.DrainShadows(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls := h.mock.count("b"); calls != 1 {
		t.Fatalf("shadow calls across one miss and one hit = %d, want 1", calls)
	}
}

func TestCallerOptOutWinsWhenNoCacheBackendIsConfigured(t *testing.T) {
	h, _ := cacheHarness(t)
	h.gateway.Settle.cache = nil
	body := []byte(`{"model":"` + routeSlug + `","messages":[{"role":"user","content":"hello"}]}`)
	for i, tc := range []struct {
		control string
		reason  usage.CacheLookupReason
	}{
		{"no-store", usage.CacheLookupNoStore},
		{"", usage.CacheLookupUnavailable},
	} {
		r := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, body, map[string]string{"X-OLP-Cache": tc.control})
		_ = r.Body.Close()
		if got := r.Header.Get("X-OLP-Cache"); r.StatusCode != http.StatusOK || got != "bypass" {
			t.Fatalf("control=%q status=%d cache=%q", tc.control, r.StatusCode, got)
		}
		if got := h.sink.await(t, i+1)[i].CacheLookupReason; got != tc.reason {
			t.Fatalf("control=%q reason=%q, want %q", tc.control, got, tc.reason)
		}
	}
}

func TestExactCacheUsesEffectiveChatChoiceCount(t *testing.T) {
	for _, tc := range []struct {
		name, defaultN, callerFields string
		choices, calls               int
		results                      [2]string
		reason                       usage.CacheLookupReason
	}{
		{"effective multiple choices", "2", "", 2, 2, [2]string{"bypass", "bypass"}, usage.CacheLookupMultipleChoices},
		{"requested multiple choices", "1", `,"n":2`, 2, 2, [2]string{"bypass", "bypass"}, usage.CacheLookupMultipleChoices},
		{"multiple choices in exponent form", "1", `,"n":2e0`, 2, 2, [2]string{"bypass", "bypass"}, usage.CacheLookupMultipleChoices},
		{"one choice", "1", "", 1, 1, [2]string{"miss", "hit"}, ""},
		{"one choice in decimal form", "2", `,"n":1.0`, 1, 1, [2]string{"miss", "hit"}, ""},
		{"caller overrides default", "2", `,"n":1`, 1, 1, [2]string{"miss", "hit"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, memory := cacheHarness(t)
			h.republish(func(s *routing.Snapshot, a, _ routing.Provider) {
				a.OperationDefaults = map[string]connectors.DefaultSet{
					"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{"n": json.RawMessage(tc.defaultN)}},
				}
				s.Providers[a.ID] = a
			})
			choices := [...]string{
				`{"index":0,"message":{"role":"assistant","content":"first"},"finish_reason":"stop"}`,
				`{"index":1,"message":{"role":"assistant","content":"second"},"finish_reason":"stop"}`,
			}
			h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					N float64 `json:"n"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.N != float64(tc.choices) {
					t.Errorf("provider request n = %g, want %d (decode error: %v)", request.N, tc.choices, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":%q,"choices":[%s],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`, modelA, strings.Join(choices[:tc.choices], ","))
			})
			body := []byte(`{"model":"` + routeSlug + `","messages":[{"role":"user","content":"hello"}]` + tc.callerFields + `}`)
			for i, want := range tc.results {
				response := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, body, nil)
				var reply struct {
					Choices []json.RawMessage `json:"choices"`
				}
				err := json.NewDecoder(response.Body).Decode(&reply)
				_ = response.Body.Close()
				if got := response.Header.Get("X-OLP-Cache"); response.StatusCode != http.StatusOK || got != want || err != nil || len(reply.Choices) != tc.choices {
					t.Errorf("request %d: status=%d cache=%q choices=%d decode error=%v, want status=200 cache=%q choices=%d", i+1, response.StatusCode, got, len(reply.Choices), err, want, tc.choices)
				}
				if ev := h.sink.await(t, i+1)[i]; ev.CacheResult != want || ev.CacheLookupReason != tc.reason {
					t.Errorf("request %d: accounting cache=%q reason=%q, want %q / %q", i+1, ev.CacheResult, ev.CacheLookupReason, want, tc.reason)
				}
			}
			if got := h.mock.count("a"); got != tc.calls {
				t.Errorf("provider calls = %d, want %d", got, tc.calls)
			}
			if tc.choices > 1 {
				memory.mu.Lock()
				commands := memory.commands
				memory.mu.Unlock()
				if commands != 0 {
					t.Errorf("cache backend received %d commands for a bypassed request", commands)
				}
			}
		})
	}
}

func TestResponseCacheClientSurfaces(t *testing.T) {
	for _, tc := range []struct {
		name, kind, profile, surface, path, body, reply, stream string
	}{
		{"chat", "openai", "openai-chat", "openai", "/v1/chat/completions", `{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`, benchChat, "openai-chat"},
		{"responses", "openai", "openai-responses", "openai", "/v1/responses", `{"model":"team-chat","input":"hello","store":false}`, `{"id":"resp_1","object":"response","model":"model-a","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}`, "responses"},
		{"anthropic", "anthropic", "anthropic-messages", "anthropic", "/anthropic/v1/messages", `{"model":"team-chat","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`, `{"id":"msg_1","type":"message","role":"assistant","model":"model-a","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`, "anthropic-messages"},
		{"gemini", "gemini", "gemini-generation", "gemini", "/gemini/v1beta/models/team-chat:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"candidateCount":1e0}}`, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5}}`, "gemini-generate-content"},
		{"bedrock", "bedrock", "bedrock-converse", "bedrock", "/bedrock/model/team-chat/converse", `{"messages":[{"role":"user","content":[{"text":"hello"}]}],"inferenceConfig":{"maxTokens":16}}`, `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"end_turn","usage":{"inputTokens":2,"outputTokens":3,"totalTokens":5},"metrics":{"latencyMs":1}}`, "bedrock"},
		{"bedrock-transformed", "bedrock", "bedrock-converse", "bedrock", "/bedrock/model/team-chat/converse", `{"messages":[{"role":"user","content":[{"text":"hello"}]}],"inferenceConfig":{"maxTokens":16}}`, `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"end_turn","usage":{"inputTokens":2,"outputTokens":3,"totalTokens":5},"metrics":{"latencyMs":1}}`, "bedrock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"unary", "streaming"} {
				t.Run(mode, func(t *testing.T) {
					h, _ := enableTestCache(t, strictHarness(t, func(snapshot *routing.Snapshot) {
						for id, provider := range snapshot.Providers {
							provider.Kind, provider.ProfileID = connectors.Kind(tc.kind), tc.profile
							provider.ProfileRevision = connectors.ProfileRevision
							provider.VendorID = ""
							if tc.kind == "bedrock" {
								provider.CloudRegion = "us-east-1"
								provider.AuthMode = "static"
							}
							provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: tc.surface, Mode: mode}}
							snapshot.Providers[id] = provider
						}
						if tc.name == "bedrock-transformed" {
							route := snapshot.Routes[routeSlug]
							route.Fidelity.Mode = routing.FidelityTransformed
							snapshot.Routes[routeSlug] = route
						}
					}))
					path, body := tc.path, tc.body
					if tc.kind == "bedrock" {
						serveBedrock(t, h)
					}
					reply, contentType := []byte(tc.reply), "application/json"
					if mode == "streaming" {
						contentType = "text/event-stream"
						switch tc.stream {
						case "bedrock":
							path += "-stream"
							contentType = "application/vnd.amazon.eventstream"
							reply = cacheBedrockStream(t)
						case "responses":
							body = strings.TrimSuffix(body, "}") + `,"stream":true}`
							reply = nil
							for _, event := range streamedEvents("hello") {
								reply = append(reply, []byte("data: "+event+"\n\n")...)
							}
						default:
							if tc.name == "gemini" {
								path = strings.Replace(path, ":generateContent", ":streamGenerateContent?alt=sse", 1)
							} else {
								body = strings.TrimSuffix(body, "}") + `,"stream":true}`
							}
							var err error
							reply, err = fixtures.Files.ReadFile("streams/" + tc.stream + ".sse")
							if err != nil {
								t.Fatal(err)
							}
						}
					}
					h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", contentType)
						_, _ = w.Write(reply)
					})
					var first []byte
					headers := map[string]string{}
					if tc.name == "anthropic" {
						headers["Anthropic-Version"] = "2023-06-01"
					}
					for i := range 2 {
						response := h.do(t.Context(), "POST", path, fullKey, []byte(body), headers)
						got, _ := io.ReadAll(response.Body)
						_ = response.Body.Close()
						want := "miss"
						if i == 1 {
							want = "hit"
						}
						if response.StatusCode != 200 || response.Header.Get("X-OLP-Cache") != want {
							t.Fatalf("%d: status=%d cache=%s body=%s", i, response.StatusCode, response.Header.Get("X-OLP-Cache"), got)
						}
						if i == 0 {
							first = got
						} else if !bytes.Equal(first, got) || h.mock.count("a") != 1 {
							t.Fatal("replay changed the response or reached the provider")
						}
					}
				})
			}
		})
	}
}

var RegisterBedrock func(Assembly, *http.ServeMux, *resources.Store)

func serveBedrock(t *testing.T, h *harness) {
	t.Helper()
	h.server = httptest.NewServer(bedrockMux(t, h))
	t.Cleanup(h.server.Close)
}

func bedrockMux(t *testing.T, h *harness) *http.ServeMux {
	t.Helper()
	credentials := map[string][]byte{}
	for _, provider := range h.rt.release.Snapshot().Providers() {
		credentials[*provider.ActiveCredential] = []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"test-bedrock-secret-for-cache"}`)
	}
	var err error
	h.rt.release, err = release.NewRelease(h.rt.release.ID, h.rt.release.Sequence, h.rt.release.Snapshot().Clone(), credentials)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	RegisterBedrock(h.gateway, mux, resources.New(nil))
	return mux
}

func bedrockEvent(t *testing.T, kind string, payload any) *eventstream.Message {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	h := eventstream.Headers{}
	h.Set(":message-type", eventstream.StringValue("event"))
	h.Set(":event-type", eventstream.StringValue(kind))
	return &eventstream.Message{Headers: h, Payload: raw}
}

func bedrockMetadata(payload string) *eventstream.Message {
	h := eventstream.Headers{}
	h.Set(":message-type", eventstream.StringValue("event"))
	h.Set(":event-type", eventstream.StringValue("metadata"))
	return &eventstream.Message{Headers: h, Payload: []byte(payload)}
}

func cacheBedrockStream(t *testing.T) []byte {
	t.Helper()
	var body bytes.Buffer
	for _, event := range []*eventstream.Message{
		bedrockEvent(t, "messageStart", map[string]any{"role": "assistant"}),
		bedrockEvent(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]string{"text": "hello"}}),
		bedrockEvent(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0}),
		bedrockEvent(t, "messageStop", map[string]string{"stopReason": "end_turn"}),
		bedrockMetadata(`{"usage":{"inputTokens":2,"outputTokens":3,"totalTokens":5},"metrics":{"latencyMs":1}}`),
	} {
		if err := eventstream.NewEncoder().Encode(&body, *event); err != nil {
			t.Fatal(err)
		}
	}
	return body.Bytes()
}

func TestCachedTransformedBedrockRejectsInvalidUsage(t *testing.T) {
	for _, mode := range []string{"none", "exact", "prompt"} {
		for _, valid := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/valid=%t", mode, valid), func(t *testing.T) {
				h := strictHarness(t, func(snapshot *routing.Snapshot) {
					for id, provider := range snapshot.Providers {
						provider.Kind, provider.ProfileID, provider.ProfileRevision, provider.VendorID = "bedrock", "bedrock-converse", connectors.ProfileRevision, ""
						provider.CloudRegion, provider.AuthMode = "us-east-1", "static"
						provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "bedrock", Mode: "unary"}}
						snapshot.Providers[id] = provider
					}
					route := snapshot.Routes[routeSlug]
					route.Fidelity.Mode = routing.FidelityTransformed
					if mode == "prompt" {
						route.PromptCache = &cachepolicy.PromptPolicy{}
					}
					snapshot.Routes[routeSlug] = route
				})
				if mode == "exact" {
					enableTestCache(t, h)
				}
				serveBedrock(t, h)
				usage := `{"inputTokens":2}`
				if valid {
					usage = `{"inputTokens":2,"outputTokens":3,"totalTokens":5}`
				}
				h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"end_turn","usage":%s}`, usage)
				})
				response := h.do(t.Context(), "POST", "/bedrock/model/team-chat/converse", fullKey, []byte(`{"messages":[{"role":"user","content":[{"text":"hello"}]}],"inferenceConfig":{"maxTokens":16}}`), nil)
				body, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				want := http.StatusBadGateway
				if valid {
					want = http.StatusOK
				}
				if response.StatusCode != want {
					t.Fatalf("status=%d body=%s, want %d", response.StatusCode, body, want)
				}
				evidence := h.sink.last(t)
				if valid {
					if evidence.Outcome != "success" || len(evidence.Attempts) != 1 || evidence.Attempts[0].Usage == nil {
						t.Fatalf("successful usage missing: %+v", evidence)
					}
				} else if evidence.Outcome != "failure" || len(evidence.Attempts) != 1 || evidence.Attempts[0].Class != "protocol" {
					t.Fatalf("malformed usage recorded as success: %+v", evidence)
				}
			})
		}
	}
}

type cachedAnswer struct {
	result, age, body string
	asked             bool
}

type cacheCallers struct {
	t *testing.T
	h *harness
}

func (c cacheCallers) ask(key, body string, headers map[string]string) cachedAnswer {
	c.t.Helper()
	before := c.h.mock.count("a") + c.h.mock.count("b")
	r := c.h.do(c.t.Context(), http.MethodPost, "/v1/chat/completions", key, []byte(body), headers)
	defer func() { _ = r.Body.Close() }()
	raw, _ := io.ReadAll(r.Body)
	if r.StatusCode != http.StatusOK {
		c.t.Fatalf("%d %s", r.StatusCode, raw)
	}
	return cachedAnswer{result: r.Header.Get("X-OLP-Cache"), age: r.Header.Get("Age"), body: string(raw), asked: c.h.mock.count("a")+c.h.mock.count("b") != before}
}

func (c cacheCallers) stores(what, key, body string, headers map[string]string) cachedAnswer {
	c.t.Helper()
	answer := c.ask(key, body, headers)
	if answer.result != "miss" || !answer.asked || answer.age != "" {
		c.t.Fatalf("%s: got %s (provider asked %v, age %q), want a miss that asks the provider", what, answer.result, answer.asked, answer.age)
	}
	return answer
}

func (c cacheCallers) replays(what, key, body string, headers map[string]string, stored cachedAnswer) {
	c.t.Helper()
	answer := c.ask(key, body, headers)
	if answer.result != "hit" || answer.asked || answer.body != stored.body {
		c.t.Fatalf("%s: got %s (provider asked %v), want the stored reply without asking the provider", what, answer.result, answer.asked)
	}
	if age, err := strconv.Atoi(answer.age); err != nil || age < 0 {
		c.t.Fatalf("%s: a replayed reply states age %q", what, answer.age)
	}
}

func (c cacheCallers) publish(policy cachepolicy.Policy, edit func(*routing.Route)) {
	c.t.Helper()
	c.h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Cache = &policy
		if edit != nil {
			edit(&route)
		}
		s.Routes[routeSlug] = route
	})
}

func TestCacheIsolationByScopeHeadersAndRelease(t *testing.T) {
	h, _ := cacheHarness(t)
	project := uuid.NewString()
	inference := authority.KeyPolicy{Scopes: []string{"inference"}}
	h.rt.mu.Lock()
	h.rt.keys["colleague"] = authority.Authority{ID: uuid.NewString(), Policy: inference}
	h.rt.keys["member"] = authority.Authority{ID: uuid.NewString(), ProjectID: &project, Policy: inference}
	h.rt.keys["teammate"] = authority.Authority{ID: uuid.NewString(), ProjectID: &project, Policy: inference}
	h.rt.mu.Unlock()
	callers := cacheCallers{t: t, h: h}
	chat := func(more, content string) string {
		return `{"model":"` + routeSlug + `",` + more + `"messages":[{"role":"user","content":"` + content + `"}]}`
	}
	hello := chat("", "hello")

	stored := callers.stores("the first request", fullKey, hello, nil)
	callers.replays("the same request", fullKey, hello, nil, stored)
	callers.replays("a header no provider reads", fullKey, hello, map[string]string{"User-Agent": "another-client"}, stored)
	callers.stores("another key under key scope", "colleague", hello, nil)
	beta := map[string]string{"OpenAI-Beta": "responses=v9"}
	optedIn := callers.stores("a provider opt-in header", fullKey, hello, beta)
	callers.replays("the same opt-in header", fullKey, hello, beta, optedIn)
	callers.stores("another message", fullKey, chat("", "goodbye"), nil)

	callers.publish(cachepolicy.Policy{Mode: "exact"}, func(route *routing.Route) { route.OverallTimeout = 4000 })
	callers.stores("the same request after the route changed", fullKey, hello, nil)

	h.republish(func(s *routing.Snapshot, a, _ routing.Provider) {
		a.RevisionID = uuid.NewString()
		s.Providers[a.ID] = a
	})
	callers.stores("the same request after the provider changed", fullKey, hello, nil)

	callers.publish(cachepolicy.Policy{Mode: "exact", Scope: "route"}, nil)
	shared := callers.stores("the first request under route scope", fullKey, hello, nil)
	callers.replays("another key under route scope", "colleague", hello, nil, shared)

	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusInternalServerError)
	})
	if answer := callers.ask(fullKey, chat("", "served elsewhere"), nil); answer.result != "miss" || h.mock.count("b") != 1 {
		t.Fatalf("fallback answered %s after %d calls to the second provider", answer.result, h.mock.count("b"))
	}
	h.mock.set("a", completion(modelA, answerText))
	callers.stores("a request the fallback provider answered", fullKey, chat("", "served elsewhere"), nil)

	callers.publish(cachepolicy.Policy{Mode: "exact", Scope: "project"}, func(route *routing.Route) { route.ProjectID = &project })
	owned := callers.stores("the first request under project scope", "member", hello, nil)
	callers.replays("another key of the project", "teammate", hello, nil, owned)
	callers.publish(cachepolicy.Policy{Mode: "exact"}, nil)
	callers.stores("a project key under key scope", "member", hello, nil)
	callers.stores("another project key under key scope", "teammate", hello, nil)

	stream, err := fixtures.Files.ReadFile("streams/openai-chat.sse")
	if err != nil {
		t.Fatal(err)
	}
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(stream)
	})
	callers.publish(cachepolicy.Policy{Mode: "exact", Streaming: "replay"}, nil)
	plain := callers.stores("a stream", "member", chat(`"stream":true,`, "hello"), nil)
	callers.replays("the same stream", "member", chat(`"stream":true,`, "hello"), nil, plain)
	metered := callers.stores("the same stream asking for usage", "member", chat(`"stream":true,"stream_options":{"include_usage":true},`, "hello"), nil)
	if strings.Contains(plain.body, `"usage":{`) || !strings.Contains(metered.body, `"usage":{`) {
		t.Fatalf("usage reached the caller that did not ask or missed the one that did:\n%s\n%s", plain.body, metered.body)
	}
	callers.replays("the same stream asking for usage", "member", chat(`"stream":true,"stream_options":{"include_usage":true},`, "hello"), nil, metered)
}

func TestCacheHitAvoidedCostAndBudgetCharges(t *testing.T) {
	h, _ := cacheHarness(t)
	callers := cacheCallers{t: t, h: h}
	var kind string
	h.republish(func(_ *routing.Snapshot, a, _ routing.Provider) { kind = string(a.Kind) })
	h.rt.inputs = signals.New(signals.Data{RefreshedAt: time.Now(), Prices: []rates.RoutingPrice{
		*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: kind, Model: modelA, Operation: "generation", TokenRates: rates.TokenRates{InputPerMillion: new("1000000"), OutputPerMillion: new("2000000")}, Currency: "USD"}}),
	}})
	body := `{"model":"` + routeSlug + `","messages":[{"role":"user","content":"hello"}]}`
	hit := func(policy cachepolicy.Policy) *usage.CacheEvidence {
		t.Helper()
		callers.publish(policy, nil)
		stored := callers.stores("the first request", fullKey, body, nil)
		callers.replays("the same request", fullKey, body, nil, stored)
		attempts := h.sink.last(t).Attempts
		if len(attempts) != 1 || attempts[0].Class != "cache_hit" || attempts[0].Cache == nil {
			t.Fatalf("a replayed reply recorded %#v", attempts)
		}
		return attempts[0].Cache
	}
	free := hit(cachepolicy.Policy{Mode: "exact"})
	if free.AvoidedCost != "8" || free.Currency != "USD" || free.BudgetCost != "" || free.BudgetCharge != "" {
		t.Fatalf("a hit that counts against nothing recorded %#v, want 2 input and 3 output tokens avoided at 1 and 2 each", free)
	}
	counted := hit(cachepolicy.Policy{Mode: "exact", CountHitsAgainst: []string{"requests", "budgets"}})
	if counted.AvoidedCost != "8" || counted.BudgetCost != "8" || counted.BudgetCharge != "8" {
		t.Fatalf("a hit that counts against budgets recorded %#v", counted)
	}
}

func TestRequestSpansForCacheLookupAndGuardrailBlock(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter)).Tracer("gateway")
	ended := make(chan struct{}, 1)
	h, _ := enableTestCache(t, newHarnessWrapped(t, Config{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, root := tracer.Start(r.Context(), "request")
			next.ServeHTTP(w, r.WithContext(ctx))
			root.End()
			ended <- struct{}{}
		})
	}))
	chat := func(content string) (int, tracetest.SpanStubs) {
		exporter.Reset()
		resp, _ := h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"`+content+`"}]`)
		<-ended
		return resp.StatusCode, exporter.GetSpans()
	}
	const keywords = `{"words":["forbidden"]}`
	installTestGuardrail(t, h, guardrail.InputParallel, guardrail.Block, "builtin.keywords", keywords)
	for _, result := range []string{"miss", "hit"} {
		status, spans := chat("hello")
		if status != http.StatusOK {
			t.Fatalf("response status %d", status)
		}
		root := spans[len(spans)-1]
		var lookups, checks int
		for _, s := range spans {
			switch s.Name {
			case "guardrail":
				attrs := attribute.NewSet(s.Attributes...)
				phase, _ := attrs.Value("olp.guardrail_phase")
				if phase.AsString() == string(guardrail.InputParallel) {
					checks++
				}
			case "cache.lookup":
				lookups++
				attrs := attribute.NewSet(s.Attributes...)
				got, _ := attrs.Value("olp.cache_result")
				if root.Name != "request" || s.Parent.SpanID() != root.SpanContext.SpanID() || got.AsString() != result {
					t.Fatalf("lookup %q, parent %v, root %v", got.AsString(), s.Parent, root.SpanContext)
				}
			}
		}
		if lookups != 1 || checks != 1 {
			t.Fatalf("cache %s had %d lookups and %d parallel input checks, want one each", result, lookups, checks)
		}
	}
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Targets = route.Targets[:1]
		s.Routes[routeSlug] = route
	})
	installTestGuardrail(t, h, guardrail.Input, guardrail.Block, "builtin.keywords", keywords)
	status, spans := chat("forbidden")
	if status < 400 || len(spans) != 2 || spans[0].Name != "guardrail" || spans[1].Name != "request" || spans[0].Parent.SpanID() != spans[1].SpanContext.SpanID() {
		t.Fatalf("blocked response %d, spans %+v", status, spans)
	}
	want := attribute.NewSet(attribute.String("olp.guardrail_id", "guard"), attribute.String("olp.guardrail_phase", "input"), attribute.String("olp.guardrail_action", "block"), attribute.String("olp.guardrail_outcome", "blocked"), attribute.Int64("olp.guardrail_revision", 7))
	got := attribute.NewSet(spans[0].Attributes...)
	if !got.Equals(&want) {
		t.Errorf("guardrail attributes %v, want %v", got.ToSlice(), want.ToSlice())
	}
}

func TestTranslatedReasoningNeverEntersSharedCache(t *testing.T) {
	t.Parallel()
	h, _ := enableTestCache(t, newHarness(t, Config{}, Options{Digester: secrets.NewAuthKey(bytes.Repeat([]byte{3}, 32), "test")}))
	h.republish(func(snapshot *routing.Snapshot, provider, _ routing.Provider) {
		provider.Kind, provider.ProfileID, provider.ProfileRevision = connectors.KindAnthropic, "anthropic-messages", connectors.ProfileRevision
		snapshot.Providers[provider.ID] = provider
		route := snapshot.Routes[routeSlug]
		route.Targets = route.Targets[:1]
		route.Cache.Scope = "route"
		snapshot.Routes[routeSlug] = route
	})
	const reply = `{"id":"msg_1","type":"message","role":"assistant","model":"model-a","content":[{"type":"thinking","thinking":"public","signature":"upstream-only"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":4}}`
	h.mock.set("a", status(http.StatusOK, reply))
	const request = `{"model":"team-chat","store":false,"max_output_tokens":90,"input":[{"role":"user","content":"start"}`
	post := func(body string) (http.Header, []byte) {
		t.Helper()
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(body), nil)
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("response %d %s %v", resp.StatusCode, data, err)
		}
		return resp.Header, data
	}
	_, first := post(request + "]}")
	h.sink.await(t, 1)
	_, second := post(request + "]}")
	if h.mock.count("a") != 2 || bytes.Equal(first, second) || bytes.Contains(first, []byte("upstream-only")) {
		t.Fatalf("cache served private state or leaked a signature")
	}
	var out struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(first, &out); err != nil || !bytes.Contains(out.Output, []byte("olpr2.")) || !bytes.Contains(out.Output, []byte("public")) {
		t.Fatalf("reasoning missing from %s", first)
	}
	follow := request + "," + strings.Trim(string(out.Output), "[]") + `,{"role":"user","content":"continue"}]}`
	for _, edit := range []bool{false, true} {
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte("olpr2.")) || bytes.Contains(body, []byte("upstream-only")) == edit || !bytes.Contains(body, []byte("answer")) {
				t.Errorf("incorrect upstream history %s", body)
			}
			status(http.StatusOK, reply)(w, r)
		})
		body := follow
		if edit {
			body = strings.Replace(follow, "start", "changed", 1)
		}
		headers, _ := post(body)
		if dropped := headers.Get("X-OLP-Reasoning-State") == "dropped"; dropped != edit || headers.Get("X-OLP-Cache") != "bypass" {
			t.Fatalf("edited=%t, headers %v", edit, headers)
		}
	}
}

func TestStreamedChatReasoningRequiresOptInAndBypassesCache(t *testing.T) {
	t.Parallel()
	h, _ := enableTestCache(t, newHarness(t, Config{}, Options{Digester: secrets.NewAuthKey(bytes.Repeat([]byte{4}, 32), "test")}))
	h.republish(func(snapshot *routing.Snapshot, provider, _ routing.Provider) {
		provider.Kind, provider.ProfileID, provider.ProfileRevision = connectors.KindAnthropic, "anthropic-messages", connectors.ProfileRevision
		snapshot.Providers[provider.ID] = provider
		route := snapshot.Routes[routeSlug]
		route.Targets = route.Targets[:1]
		route.Cache.Streaming = "replay"
		snapshot.Routes[routeSlug] = route
	})
	source, err := fixtures.Files.ReadFile("streams/anthropic-messages-reasoning.sse")
	if err != nil {
		t.Fatal(err)
	}
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-OLP-Client-Contract") != "" || bytes.Contains(body, []byte("olpr2.")) {
			t.Error("gateway state escaped upstream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(source)
	})
	const request = `{"model":"team-chat","max_completion_tokens":90,"stream":true,"messages":[{"role":"user","content":"start"}]}`
	for i, contract := range []string{"", "chat-reasoning-v1", "chat-reasoning-v1"} {
		headers := map[string]string{}
		if contract != "" {
			headers["X-OLP-Client-Contract"] = contract
		}
		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(request), headers)
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || bytes.Contains(data, []byte("opaque-signature")) || !bytes.Contains(data, []byte("answer")) || !bytes.Contains(data, []byte("reasoning_content")) || bytes.Contains(data, []byte("olpr2.")) != (contract != "") {
			t.Fatalf("chat stream %d status %d, %s, error %v", i, resp.StatusCode, data, err)
		}
		h.sink.await(t, i+1)
	}
	if h.mock.count("a") != 3 {
		t.Fatal("cached a stream containing replay state")
	}
}

type cancelOnFlush struct {
	streamRecorder
	cancel context.CancelFunc
}

func (w cancelOnFlush) Flush() {
	w.streamRecorder.Flush()
	w.cancel()
}

func TestCancelledCacheReplayKeepsDeliveredFramesCommitted(t *testing.T) {
	t.Parallel()
	h, _ := cacheHarness(t)
	frames, err := fixtures.Files.ReadFile("streams/openai-chat.sse")
	if err != nil {
		t.Fatal(err)
	}
	h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(frames)
	})
	request := func(ctx context.Context) *http.Request {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"team-chat","messages":[{"role":"user","content":"hello"}],"stream":true}`))
		r.Header.Set("Authorization", "Bearer "+fullKey)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	first := streamRecorder{httptest.NewRecorder()}
	h.server.Config.Handler.ServeHTTP(first, request(t.Context()))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	replay := cancelOnFlush{streamRecorder{httptest.NewRecorder()}, cancel}
	h.server.Config.Handler.ServeHTTP(replay, request(ctx))
	if replay.Header().Get("X-OLP-Cache") != "hit" || replay.Body.Len() == 0 || replay.Body.Len() >= first.Body.Len() {
		t.Fatalf("expected a partial cache hit, got %v %s", replay.Header(), replay.Body)
	}
	env := h.sink.last(t)
	if env.Outcome != "cancelled" || !env.Committed || len(env.Attempts) != 1 || !env.Attempts[0].Committed || env.Attempts[0].Class != events.ClassCacheHit {
		t.Fatalf("replay outcome = %s, committed = %t, attempts = %+v", env.Outcome, env.Committed, env.Attempts)
	}
}
