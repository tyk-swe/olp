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
	"testing"
	"time"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/connectors"
	cachepolicy "github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
	"github.com/tyk-swe/olp/tests/fixtures"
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

func TestResponseCacheReplayDoesNotMirror(t *testing.T) {
	t.Parallel()
	h, wait := harnessWithCompletion(t, Config{}, Options{})
	enableTestCache(t, h)
	h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
		route := snapshot.Routes[routeSlug]
		route.Targets = slices.Clone(route.Targets)
		route.Targets[1].Shadow = &routing.Shadow{SampleRate: 1}
		snapshot.Routes[routeSlug] = route
	})
	for _, want := range []string{"miss", "hit"} {
		response, body := h.chat(fullKey, nil)
		wait()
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
							h.sink.await(t, 1)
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
	c.h.sink.mu.Lock()
	expected := len(c.h.sink.envs) + 1
	c.h.sink.mu.Unlock()
	before := c.h.mock.count("a") + c.h.mock.count("b")
	r := c.h.do(c.t.Context(), http.MethodPost, "/v1/chat/completions", key, []byte(body), headers)
	defer func() { _ = r.Body.Close() }()
	raw, _ := io.ReadAll(r.Body)
	if r.StatusCode != http.StatusOK {
		c.t.Fatalf("%d %s", r.StatusCode, raw)
	}
	c.h.sink.await(c.t, expected)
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

func TestWildcardCachePreservesRequestedModel(t *testing.T) {
	t.Parallel()
	h, _ := cacheHarness(t)
	h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
		route := snapshot.Routes[routeSlug]
		delete(snapshot.Routes, routeSlug)
		route.Slug = "team/*"
		// Aliases on a wildcard route can share a fixed upstream target.
		route.Targets = route.Targets[:1]
		snapshot.Routes[route.Slug] = route
	})
	c := cacheCallers{t: t, h: h}
	for _, slug := range []string{"team/first", "team/second"} {
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, slug)
		stored := c.stores(slug, fullKey, body, nil)
		var reply struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal([]byte(stored.body), &reply); err != nil || reply.Model != slug {
			t.Errorf("requested %q, response = %s", slug, stored.body)
		}
		c.replays(slug, fullKey, body, nil, stored)
	}
}

func TestResponseCacheNamespaceDirective(t *testing.T) {
	t.Parallel()
	h, _ := cacheHarness(t)
	c := cacheCallers{t: t, h: h}
	body := `{"model":"` + routeSlug + `","messages":[{"role":"user","content":"hello"}]}`

	var calls int
	h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-%d","object":"chat.completion","created":1800000000,"model":"%s","choices":[{"index":0,"message":{"role":"assistant","content":"reply-%d"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`, calls, modelA, calls)
	})

	defaultStored := c.stores("default namespace", fullKey, body, nil)
	tenantAStored := c.stores("tenant-a namespace", fullKey, body, map[string]string{"X-OLP-Cache": "namespace=tenant-a"})
	tenantBStored := c.stores("tenant-b namespace", fullKey, body, map[string]string{"X-OLP-Cache": "namespace=tenant-b"})

	if defaultStored.body == tenantAStored.body || tenantAStored.body == tenantBStored.body {
		t.Fatalf("expected distinct upstream responses across namespaces")
	}

	c.replays("default namespace", fullKey, body, nil, defaultStored)
	c.replays("tenant-a namespace", fullKey, body, map[string]string{"X-OLP-Cache": "namespace=tenant-a"}, tenantAStored)
	c.replays("tenant-b namespace", fullKey, body, map[string]string{"X-OLP-Cache": "namespace=tenant-b"}, tenantBStored)

	// Invalid namespace directive returns 400 invalid_cache_control.
	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(body), map[string]string{"X-OLP-Cache": "namespace=invalid space"})
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_cache_control") {
		t.Fatalf("invalid namespace: status=%d body=%s", resp.StatusCode, raw)
	}
}
