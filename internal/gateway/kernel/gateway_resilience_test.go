package kernel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/routing"
)

type entryReply struct {
	status int
	retry  string
	code   string
	param  string
}

func enter(t *testing.T, h *harness, headers map[string]string, body string) entryReply {
	t.Helper()
	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(body), headers)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var decoded struct {
		Error struct {
			Code  string  `json:"code"`
			Param *string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("reply %q is not JSON: %v", raw, err)
	}
	reply := entryReply{status: resp.StatusCode, retry: resp.Header.Get("X-Should-Retry"), code: decoded.Error.Code}
	if decoded.Error.Param != nil {
		reply.param = *decoded.Error.Param
	}
	return reply
}

func failingProvider(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, `{"error":{"message":"boom","type":"server_error"}}`)
}

const entryChat = `{"model":"` + routeSlug + `","messages":[{"role":"user","content":"hi"}]}`

func TestProviderFallbackByFidelity(t *testing.T) {
	for name, tc := range map[string]struct {
		harness *harness
		want    entryReply
		second  int
	}{
		"transformed": {newHarness(t, Config{}), entryReply{status: http.StatusBadGateway, code: "upstream_unavailable"}, 1},
		"strict":      {strictHarness(t, nil), entryReply{status: http.StatusBadGateway, code: "ambiguous_upstream_result", retry: "false"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := tc.harness
			h.mock.set("a", failingProvider)
			h.mock.set("b", failingProvider)
			if got := enter(t, h, nil, entryChat); got != tc.want {
				t.Errorf("reply = %+v, want %+v", got, tc.want)
			}
			if first, second := h.mock.count("a"), h.mock.count("b"); first != 1 || second != tc.second {
				t.Errorf("provider calls = %d and %d, want 1 and %d", first, second, tc.second)
			}
			if env := h.sink.last(t); env.Status != http.StatusBadGateway || len(env.Attempts) != 1+tc.second {
				t.Errorf("recorded status %d with %d attempts, want 502 with %d", env.Status, len(env.Attempts), 1+tc.second)
			}
		})
	}
}

func TestGenerationCapabilityRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		for _, provider := range []routing.Provider{a, b} {
			provider.Capabilities = provider.Capabilities[:1]
			provider.Models = map[string]json.RawMessage{provider.Capabilities[0].Model: json.RawMessage(`{"supported_parameters":[]}`)}
			snapshot.Providers[provider.ID] = provider
		}
	})
	stream := strings.Replace(entryChat, `"messages"`, `"stream":true,"messages"`, 1)
	if got := enter(t, h, nil, stream); got != (entryReply{status: 400, code: "capability_not_certified", param: "stream"}) {
		t.Errorf("uncertified streaming reply = %+v", got)
	}
	headers := map[string]string{"X-OLP-Routing": `{"require_parameters":true}`}
	body := strings.Replace(entryChat, `"messages"`, `"temperature":0.4,"messages"`, 1)
	if got := enter(t, h, headers, body); got != (entryReply{status: 400, code: "unsupported_parameter", param: "temperature"}) {
		t.Errorf("unsupported control reply = %+v", got)
	}
	if calls := h.mock.count("a") + h.mock.count("b"); calls != 0 {
		t.Fatalf("sent %d incompatible requests", calls)
	}
	h.republish(func(snapshot *routing.Snapshot, _, b routing.Provider) {
		b.Models = map[string]json.RawMessage{modelB: json.RawMessage(`{"supported_parameters":["temperature"]}`)}
		snapshot.Providers[b.ID] = b
	})
	route, _ := h.rt.Release().Snapshot().FindRoute(routeSlug)
	onlyFirst := map[string]string{"X-OLP-Routing": `{"require_parameters":true,"only":["provider:` + route.Targets[0].ProviderID + `"]}`}
	if got := enter(t, h, onlyFirst, body); got != (entryReply{status: 400, code: "unsupported_parameter", param: "temperature"}) {
		t.Errorf("excluded provider masked unsupported control: %+v", got)
	}
	if got := enter(t, h, headers, body); got.status != 200 || h.mock.count("a") != 0 || h.mock.count("b") != 1 {
		t.Fatalf("compatible second candidate was not used: %+v", got)
	}
}

func TestInvalidRequestsRecordedBeforeDispatch(t *testing.T) {
	image := `{"model":"` + routeSlug + `","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAAAAAA"}}]}]}`
	approval := `{"model":"` + routeSlug + `","messages":[{"role":"user","content":"hi"}],"olp_approval":{"approved":true}}`
	for name, tc := range map[string]struct {
		headers map[string]string
		body    string
		want    entryReply
	}{
		"routing preferences that are not an object": {map[string]string{"X-OLP-Routing": "{"}, entryChat,
			entryReply{status: http.StatusBadRequest, code: "invalid_request", param: "X-OLP-Routing"}},
		"a priority above the key's ceiling": {map[string]string{"X-OLP-Routing": `{"priority":"critical"}`}, entryChat,
			entryReply{status: http.StatusBadRequest, code: "priority_increase_forbidden", param: "X-OLP-Routing"}},
		"attribution that is not an object": {map[string]string{"X-OLP-Attribution": "!!!"}, entryChat,
			entryReply{status: http.StatusBadRequest, code: "invalid_attribution"}},
		"inline media over the installation limit": {nil, image,
			entryReply{status: http.StatusBadRequest, code: "unsupported_parameter", param: "content"}},
		"a tool approval on a route that runs no tools": {nil, approval,
			entryReply{status: http.StatusForbidden, code: "tool_approval_invalid"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, Config{InlineMedia: protocols.InlineMediaLimits{Items: 4, ItemBytes: 2, TotalBytes: 2}})
			if got := enter(t, h, tc.headers, tc.body); got != tc.want {
				t.Errorf("reply = %+v, want %+v", got, tc.want)
			}
			if calls := h.mock.count("a") + h.mock.count("b"); calls != 0 {
				t.Errorf("provider calls = %d, want none", calls)
			}
			if env := h.sink.last(t); env.Status != tc.want.status || len(env.Attempts) != 0 {
				t.Errorf("recorded status %d with %d attempts, want %d with none", env.Status, len(env.Attempts), tc.want.status)
			}
		})
	}
}

type lostCaller struct {
	header       http.Header
	write, flush error
}

func (c lostCaller) Header() http.Header            { return c.header }
func (lostCaller) WriteHeader(int)                  {}
func (c lostCaller) Write(b []byte) (int, error)    { return len(b), c.write }
func (lostCaller) SetReadDeadline(time.Time) error  { return nil }
func (lostCaller) SetWriteDeadline(time.Time) error { return nil }
func (c lostCaller) FlushError() error              { return c.flush }

func TestUnaryDeliveryRequiresSuccessfulWrite(t *testing.T) {
	gone := errors.New("caller is gone")
	lost := func(caller lostCaller) func(*harness) {
		return func(h *harness) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(entryChat))
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/json")
			h.server.Config.Handler.ServeHTTP(caller, req)
		}
	}
	for name, tc := range map[string]struct {
		send      func(*harness)
		outcome   string
		delivered bool
	}{
		"received": {func(h *harness) {
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(entryChat), nil)
			_ = resp.Body.Close()
		}, "success", true},
		"reply not written": {lost(lostCaller{header: http.Header{}, write: gone}), "cancelled", false},
		"reply not flushed": {lost(lostCaller{header: http.Header{}, flush: gone}), "cancelled", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, Config{})
			tc.send(h)
			env := h.sink.last(t)
			attempt := env.Attempts[len(env.Attempts)-1]
			if env.Outcome != tc.outcome || !env.Committed || !attempt.Committed || (env.FirstByte != nil) != tc.delivered {
				t.Fatalf("envelope outcome %q, committed %t, attempt committed %t, first byte %v, want outcome %q and delivered %t",
					env.Outcome, env.Committed, attempt.Committed, env.FirstByte, tc.outcome, tc.delivered)
			}
		})
	}
}

const stalled = "<stalled>"

func providerStream(frames ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range frames {
			if frame == stalled {
				<-r.Context().Done()
				return
			}
			_, _ = io.WriteString(w, "data: "+frame+"\n\n")
			w.(http.Flusher).Flush()
		}
	}
}

func providerReply(status int, headers map[string]string, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

var replyErrorCode = regexp.MustCompile(`"error":\{"code":"([a-z_]+)"`)

type providerCalls struct{ a, b atomic.Int64 }

func TestFirstChunkRequiresAStreamFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		provider  http.HandlerFunc
		wantChunk bool
	}{
		{"keepalive only", providerReply(http.StatusOK, map[string]string{"Content-Type": "text/event-stream"}, ": keepalive\n\n"), false},
		{"streamed answer", streamedChat(answerText), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Config{})
			h.mock.set("a", tc.provider)
			body := strings.TrimSuffix(entryChat, "}") + `,"stream":true}`
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(body), nil)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			first := h.sink.last(t).Attempts[0]
			if (first.FirstChunk != nil) != tc.wantChunk {
				t.Fatalf("first chunk %v, want a frame %t", first.FirstChunk, tc.wantChunk)
			}
		})
	}
}

func TestMessagesPingDoesNotStartFirstChunk(t *testing.T) {
	t.Parallel()
	h := strictHarness(t, func(snapshot *routing.Snapshot) {
		for id, provider := range snapshot.Providers {
			provider.Kind, provider.ProfileID = connectors.KindAnthropic, "anthropic-messages"
			provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "anthropic", Mode: "streaming"}}
			snapshot.Providers[id] = provider
		}
	})
	h.mock.set("a", providerStream(`{"type":"ping"}`))
	body := strings.TrimSuffix(entryChat, "}") + `,"max_tokens":16,"stream":true}`
	resp := h.do(t.Context(), http.MethodPost, "/anthropic/v1/messages", fullKey, []byte(body), map[string]string{"Anthropic-Version": "2023-06-01"})
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	attempts := h.sink.last(t).Attempts
	if len(attempts) != 1 || attempts[0].Status != http.StatusOK {
		t.Fatalf("expected one accepted upstream stream, got %d attempts and HTTP %d", len(attempts), resp.StatusCode)
	}
	if first := attempts[0].FirstChunk; first != nil {
		t.Fatalf("ping-only stream recorded a first chunk at %v", *first)
	}
}

// Anthropic sends only pings while a model is busy. They are the provider's
// proof of life, relayed where the caller's dialect has them.
func TestMessagesPingsKeepAnIdleStreamAlive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, surface string
		relayed             bool
	}{
		{"native", "/anthropic/v1/messages", "anthropic", true},
		{"translated", "/v1/chat/completions", "openai", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, a, _ routing.Provider) {
				a.Kind, a.ProfileID = connectors.KindAnthropic, "anthropic-messages"
				a.Capabilities = []routing.Capability{{Model: modelA, Operation: "generation", Surface: tc.surface, Mode: "streaming"}}
				snapshot.Providers[a.ID] = a
				route := snapshot.Routes[routeSlug]
				route.Targets = route.Targets[:1]
				route.Targets[0].Timeout = 500
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				send := func(data string) {
					_, _ = io.WriteString(w, "data: "+data+"\n\n")
					w.(http.Flusher).Flush()
				}
				send(`{"type":"message_start","message":{"id":"msg","type":"message","role":"assistant","content":[],"model":"m","usage":{"input_tokens":3,"output_tokens":0}}}`)
				for range 8 {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
					send(`{"type":"ping"}`)
				}
				send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`)
				send(`{"type":"message_stop"}`)
			})
			body := strings.TrimSuffix(entryChat, "}") + `,"max_tokens":16,"stream":true}`
			resp := h.do(t.Context(), http.MethodPost, tc.path, fullKey, []byte(body), map[string]string{"Anthropic-Version": "2023-06-01"})
			raw, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			terminal := "data: [DONE]"
			if tc.relayed {
				terminal = "event: message_stop"
			}
			if err != nil || !bytes.Contains(raw, []byte(terminal)) {
				t.Fatalf("the stream did not outlast the target timeout: %d %s %v", resp.StatusCode, raw, err)
			}
			if bytes.Contains(raw, []byte("event: ping")) != tc.relayed {
				t.Fatalf("relayed pings = %t, want %t: %s", !tc.relayed, tc.relayed, raw)
			}
		})
	}
}

func TestStrictToolsSkipIncompatibleProviders(t *testing.T) {
	t.Parallel()
	const body = `{"model":"` + routeSlug + `","input":"hello","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{},"additionalProperties":false},"strict":true}]}`
	for _, compatible := range []bool{false, true} {
		h := newHarness(t, Config{})
		h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
			for _, provider := range []routing.Provider{a, b} {
				if compatible && provider.ID == b.ID {
					continue
				}
				provider.Kind, provider.ProfileID, provider.VendorID = connectors.KindGemini, "gemini-generation", "google"
				snapshot.Providers[provider.ID] = provider
			}
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(body), nil)
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || h.mock.count("a") != 0 {
			t.Fatalf("incompatible dispatch or read error: %s, %v", raw, err)
		}
		if compatible {
			if resp.StatusCode != 200 || h.mock.count("b") != 1 || !bytes.Contains(raw, []byte(`"strict":true`)) {
				t.Fatalf("compatible provider: %d %s", resp.StatusCode, raw)
			}
		} else if resp.StatusCode != 400 || h.mock.count("b") != 0 || !bytes.Contains(raw, []byte(`"unsupported_parameter"`)) {
			t.Fatalf("unsupported tools: %d %s", resp.StatusCode, raw)
		}
	}
}

func refusing(calls *atomic.Int64, refusals int64, status int, retryAfter string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) > refusals {
			completion(modelA, answerText)(w, r)
			return
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"refused"}}`)
	}
}

func unreachableLimits(t *testing.T) Options {
	t.Helper()
	return limitsWithClient(t, unreachableValkey{})
}

func limitsWithClient(t *testing.T, client scripts.Commander) Options {
	t.Helper()
	runner, err := scripts.NewRunner(client, "test")
	if err != nil {
		t.Fatal(err)
	}
	closed := func() admission.OutagePolicy { return admission.FailClosed }
	return Options{Admission: quota.NewAdmission(admission.NewDurable(runner, nil), fleet.New(runner), closed, slog.New(slog.DiscardHandler))}
}

type exhaustedRouteBudget struct{ unreachableValkey }

func (exhaustedRouteBudget) Pipeline(context.Context, ...[]string) ([]any, error) {
	return []any{[]any{int64(1), int64(0), "daily_cost", int64(250), int64(1), int64(2)}}, nil
}

func TestRouteBudgetExhaustionBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		client      scripts.Commander
		backupCalls int
		want        entryReply
	}{
		{"exhausted", exhaustedRouteBudget{}, 0, entryReply{status: http.StatusServiceUnavailable, code: "supply_budget_exhausted"}},
		{"unavailable", unreachableValkey{}, 0, entryReply{status: http.StatusServiceUnavailable, code: "upstream_unavailable"}},
		{"budget fallback", exhaustedRouteBudget{}, 1, entryReply{status: http.StatusOK}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{}, limitsWithClient(t, tc.client))
			h.republish(func(s *routing.Snapshot, _, b routing.Provider) {
				route := s.Routes[routeSlug]
				if tc.backupCalls > 0 {
					backup := route
					backup.ID, backup.RoutingID, backup.RevisionID = b.ID, b.ID, uuid.NewString()
					backup.Slug, backup.Targets = "backup", route.Targets[1:]
					s.Routes[backup.Slug] = backup
					route.Fallbacks = []routing.Fallback{{Route: backup.Slug, On: []string{routing.FallbackBudget}}}
				}
				route.Targets = route.Targets[:1]
				route.Budget = &routing.CostLimits{DailyCostLimit: new("1")}
				s.Routes[routeSlug] = route
			})
			if got := enter(t, h, nil, entryChat); got != tc.want {
				t.Fatalf("reply = %+v, want %+v", got, tc.want)
			}
			if h.mock.count("a") != 0 || h.mock.count("b") != tc.backupCalls {
				t.Fatalf("provider calls = %d/%d", h.mock.count("a"), h.mock.count("b"))
			}
		})
	}
}

type routeBudgetExhaustedWithTTL struct {
	unreachableValkey
	retryMS int64
}

func (c routeBudgetExhaustedWithTTL) Pipeline(context.Context, ...[]string) ([]any, error) {
	return []any{[]any{int64(1), int64(0), "daily_cost", c.retryMS, int64(1), int64(2)}}, nil
}

type dispatchCapExhausted struct {
	retryMS int64
}

func (c dispatchCapExhausted) replyFor(cmd []string) any {
	// Pre-dispatch Supply check passes ("check" is ARGV[3]), dispatch Reserve fails with daily_cost.
	if slices.Contains(cmd, "check") {
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(2)}
	}
	return []any{int64(1), int64(0), "daily_cost", c.retryMS, int64(1), int64(2)}
}

func (c dispatchCapExhausted) Do(_ context.Context, cmd ...string) (any, error) {
	return c.replyFor(cmd), nil
}

func (c dispatchCapExhausted) Pipeline(_ context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		replies[i] = c.replyFor(cmd)
	}
	return replies, nil
}

func TestSupplyBudgetExhaustedEmitsRetryAfter(t *testing.T) {
	t.Parallel()

	assertSupplyBudget := func(t *testing.T, resp *http.Response, wantRetryAfter string) {
		t.Helper()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", resp.StatusCode)
		}
		var decoded struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if decoded.Error.Code != "supply_budget_exhausted" {
			t.Fatalf("code = %q, want %q", decoded.Error.Code, "supply_budget_exhausted")
		}
		if got := resp.Header.Get("Retry-After"); got != wantRetryAfter {
			t.Fatalf("Retry-After = %q, want %q", got, wantRetryAfter)
		}
		if got := resp.Header.Get("X-Should-Retry"); got != "" {
			t.Fatalf("X-Should-Retry = %q, want empty", got)
		}
	}

	t.Run("pre-dispatch route_budget_exhausted preserves Retry-After", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{}, limitsWithClient(t, routeBudgetExhaustedWithTTL{retryMS: 120_000}))
		h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
			route := s.Routes[routeSlug]
			route.Targets = route.Targets[:1]
			route.Budget = &routing.CostLimits{DailyCostLimit: new("1")}
			s.Routes[routeSlug] = route
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(entryChat), nil)
		defer func() { _ = resp.Body.Close() }()
		assertSupplyBudget(t, resp, "120")
	})

	t.Run("dispatch-time cap refusal preserves Retry-After", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{}, limitsWithClient(t, dispatchCapExhausted{retryMS: 45_000}))
		h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
			route := s.Routes[routeSlug]
			route.Targets = route.Targets[:1]
			route.Budget = &routing.CostLimits{DailyCostLimit: new("1")}
			s.Routes[routeSlug] = route
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(entryChat), nil)
		defer func() { _ = resp.Body.Close() }()
		assertSupplyBudget(t, resp, "45")
	})
}

func TestRouteRetryRulesAndFallbackErrors(t *testing.T) {
	const always = 1 << 20
	brief := routing.Retry{classRateLimit: {MaxRetries: 2, BaseBackoffMS: 1, MaxBackoffMS: 1}}
	patient := routing.Retry{classRateLimit: {MaxRetries: 2, BaseBackoffMS: 1, MaxBackoffMS: 1, RespectRetryAfter: true}}
	serverRetry := routing.Retry{ClassUpstreamServer: {MaxRetries: 1, BaseBackoffMS: 1, MaxBackoffMS: 1}}
	serverRetryWithHint := routing.Retry{ClassUpstreamServer: {MaxRetries: 1, BaseBackoffMS: 1, MaxBackoffMS: 1, RespectRetryAfter: true}}
	limited := &routing.Limits{RequestsPerMinute: new(int64(5))}
	for name, tc := range map[string]struct {
		retry      routing.Retry
		refusals   [2]int64
		refusal    int
		retryAfter string
		limits     [2]*routing.Limits
		deadline   int64
		status     int
		code       string
		calls      [2]int64
		retries    []int
		budget     int
	}{
		"a rate limited provider is retried until it answers": {
			retry: brief, refusals: [2]int64{2, 0}, refusal: http.StatusTooManyRequests,
			status: http.StatusOK, calls: [2]int64{3, 0}, retries: []int{0, 1, 2},
		},
		"retries run out and the next provider serves": {
			retry: brief, refusals: [2]int64{always, 0}, refusal: http.StatusTooManyRequests,
			status: http.StatusOK, calls: [2]int64{3, 1}, retries: []int{0, 1, 2, 0}, budget: 4,
		},
		"a failure without a retry rule moves on at once": {
			retry: brief, refusals: [2]int64{always, 0}, refusal: http.StatusInternalServerError,
			status: http.StatusOK, calls: [2]int64{1, 1}, retries: []int{0, 0},
		},
		"a wait the provider asks for past the deadline is not taken": {
			retry: patient, refusals: [2]int64{always, 0}, refusal: http.StatusTooManyRequests, retryAfter: "60", deadline: 400,
			status: http.StatusOK, calls: [2]int64{1, 1}, retries: []int{0, 0},
		},
		"an unavailable provider asking for a wait past the deadline is skipped": {
			retry: serverRetryWithHint, refusals: [2]int64{1, 0}, refusal: http.StatusServiceUnavailable, retryAfter: "60", deadline: 400,
			status: http.StatusOK, calls: [2]int64{1, 1}, retries: []int{0, 0},
		},
		"an unavailable provider is retried without opting in to its wait": {
			retry: serverRetry, refusals: [2]int64{1, 0}, refusal: http.StatusServiceUnavailable, retryAfter: "60", deadline: 400,
			status: http.StatusOK, calls: [2]int64{2, 0}, retries: []int{0, 1},
		},
		"an overloaded 529 provider asking for a wait past the deadline is skipped": {
			retry: serverRetryWithHint, refusals: [2]int64{1, 0}, refusal: fault.StatusOverloaded, retryAfter: "60", deadline: 400,
			status: http.StatusOK, calls: [2]int64{1, 1}, retries: []int{0, 0},
		},
		"an overloaded 529 provider is retried without opting in to its wait": {
			retry: serverRetry, refusals: [2]int64{1, 0}, refusal: fault.StatusOverloaded, retryAfter: "60", deadline: 400,
			status: http.StatusOK, calls: [2]int64{2, 0}, retries: []int{0, 1},
		},
		"every provider overloaded 529 projects to 503 on openai": {
			refusals: [2]int64{always, always}, refusal: fault.StatusOverloaded, retryAfter: "15",
			status: http.StatusServiceUnavailable, code: "upstream_overloaded", calls: [2]int64{1, 1}, retries: []int{0, 0},
		},
		"another server error does not set the retry wait": {
			retry: serverRetryWithHint, refusals: [2]int64{1, 0}, refusal: http.StatusInternalServerError, retryAfter: "60", deadline: 400,
			status: http.StatusOK, calls: [2]int64{2, 0}, retries: []int{0, 1},
		},
		"every provider failing reports the last failure": {
			refusals: [2]int64{always, always}, refusal: http.StatusInternalServerError,
			status: http.StatusBadGateway, code: "upstream_unavailable", calls: [2]int64{1, 1}, retries: []int{0, 0},
		},
		"a provider whose limit cannot be read is passed over": {
			limits: [2]*routing.Limits{limited, nil},
			status: http.StatusOK, calls: [2]int64{0, 1}, retries: []int{0},
		},
		"no provider with a readable limit reports the limits": {
			limits: [2]*routing.Limits{limited, limited},
			status: http.StatusServiceUnavailable, code: "distributed_limits_unavailable",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var deps []Options
			if tc.limits != [2]*routing.Limits{} {
				deps = append(deps, unreachableLimits(t))
			}
			h := newHarness(t, Config{}, deps...)
			budget := 0
			h.republish(func(s *routing.Snapshot, a, b routing.Provider) {
				route := s.Routes[routeSlug]
				route.Retry = tc.retry
				route.MaxAttempts = cmp.Or(tc.budget, route.MaxAttempts)
				if tc.deadline > 0 {
					route.OverallTimeout = tc.deadline
				}
				budget = route.MaxAttempts
				s.Routes[routeSlug] = route
				for i, provider := range []routing.Provider{a, b} {
					provider.Limits = tc.limits[i]
					s.Providers[provider.ID] = provider
				}
			})
			var calls providerCalls
			h.mock.set("a", refusing(&calls.a, tc.refusals[0], tc.refusal, tc.retryAfter))
			h.mock.set("b", refusing(&calls.b, tc.refusals[1], tc.refusal, tc.retryAfter))

			reply := enter(t, h, nil, entryChat)

			if reply.status != tc.status || reply.code != tc.code {
				t.Fatalf("reply = %d %q, want %d %q", reply.status, reply.code, tc.status, tc.code)
			}
			if got := [2]int64{calls.a.Load(), calls.b.Load()}; got != tc.calls {
				t.Fatalf("provider calls = %v, want %v", got, tc.calls)
			}
			attempts := h.sink.last(t).Attempts
			retries := make([]int, len(attempts))
			for i, fact := range attempts {
				retries[i] = fact.Retry
			}
			if !slices.Equal(retries, tc.retries) {
				t.Fatalf("recorded retries = %v, want %v", retries, tc.retries)
			}
			if len(attempts) > budget {
				t.Fatalf("%d attempts ran on a route allowing %d", len(attempts), budget)
			}
		})
	}
}

func TestRetryBudgetPreservesProviderRefusal(t *testing.T) {
	h := newHarness(t, Config{})
	budget := 0
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Retry = routing.Retry{classRateLimit: {MaxRetries: 10, BaseBackoffMS: 1, MaxBackoffMS: 1}}
		budget = route.MaxAttempts
		s.Routes[routeSlug] = route
	})
	var calls providerCalls
	h.mock.set("a", refusing(&calls.a, 1<<20, http.StatusTooManyRequests, ""))
	h.mock.set("b", refusing(&calls.b, 0, 0, ""))

	reply := enter(t, h, nil, entryChat)

	if reply.status != http.StatusTooManyRequests || reply.code != "upstream_rate_limit" {
		t.Fatalf("reply = %d %q, want the provider's rate limit", reply.status, reply.code)
	}
	if calls.a.Load() != int64(budget) || calls.b.Load() != 0 {
		t.Fatalf("provider calls = %d and %d on a route allowing %d attempts", calls.a.Load(), calls.b.Load(), budget)
	}
}

func TestCancelDuringRetryBackoff(t *testing.T) {
	h := newHarness(t, Config{})
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Retry = routing.Retry{classRateLimit: {MaxRetries: 2, BaseBackoffMS: 1, MaxBackoffMS: 1, RespectRetryAfter: true}}
		s.Routes[routeSlug] = route
	})
	var calls providerCalls
	h.mock.set("a", refusing(&calls.a, 1<<20, http.StatusTooManyRequests, "2"))
	h.mock.set("b", refusing(&calls.b, 0, 0, ""))
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(entryChat))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fullKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("the caller got status %d while the route was waiting to retry", resp.StatusCode)
	}

	env := h.sink.last(t)
	if env.Outcome != "cancelled" || len(env.Attempts) != 1 || calls.a.Load() != 1 || calls.b.Load() != 0 {
		t.Fatalf("outcome = %q with %d attempts, provider calls %d and %d; want one attempt and a cancelled request", env.Outcome, len(env.Attempts), calls.a.Load(), calls.b.Load())
	}
}

type unaryAttemptSeen struct {
	class     string
	status    int
	uncertain bool
}

func TestOperationFallbackRequiresRefusal(t *testing.T) {
	const routeDeadline = 5 * time.Second
	const found = `{"type":"search","web":{"results":[{"title":"Found","url":"https://example.com/found","description":"result"}]}}`
	served := unaryAttemptSeen{"success", http.StatusOK, false}
	for name, tc := range map[string]struct {
		provider   http.HandlerFunc
		timeout    int64
		status     int
		code       string
		final      bool
		retryAfter time.Duration
		attempts   []unaryAttemptSeen
	}{
		"rate limited": {
			provider: providerReply(http.StatusTooManyRequests, map[string]string{"Retry-After": "7"}, `{"error":{"message":"slow down"}}`),
			status:   http.StatusOK, retryAfter: 7 * time.Second, attempts: []unaryAttemptSeen{{"rate_limit", http.StatusTooManyRequests, false}, served},
		},
		"credential refused": {
			provider: providerReply(http.StatusUnauthorized, nil, `{"error":{"message":"bad key"}}`),
			status:   http.StatusOK, attempts: []unaryAttemptSeen{{"credential", http.StatusUnauthorized, false}, served},
		},
		"request the provider rejects": {
			provider: providerReply(http.StatusBadRequest, nil, `{"error":{"message":"bad","type":"invalid_request_error"}}`),
			status:   http.StatusBadRequest, code: "upstream_rejected", attempts: []unaryAttemptSeen{{"upstream_client", http.StatusBadRequest, false}},
		},
		"provider error": {
			provider: providerReply(http.StatusInternalServerError, nil, `{"error":{"message":"boom"}}`),
			status:   http.StatusBadGateway, code: "ambiguous_upstream_result", final: true, attempts: []unaryAttemptSeen{{"ambiguous", http.StatusInternalServerError, true}},
		},
		"silent provider": {
			provider: providerStream(stalled), timeout: 80,
			status: http.StatusBadGateway, code: "ambiguous_upstream_result", final: true, attempts: []unaryAttemptSeen{{"ambiguous", 0, true}},
		},
		"unreadable reply": {
			provider: providerReply(http.StatusOK, nil, `not json`),
			status:   http.StatusBadGateway, code: "fidelity_protocol_violation", final: true, attempts: []unaryAttemptSeen{{"protocol", http.StatusOK, true}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
				for id, provider := range s.Providers {
					provider.VendorID = "brave"
					provider.ProfileID, provider.ProfileRevision = "brave-search", connectors.ProfileRevision
					provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "search", Surface: "openai", Mode: "unary"}}
					s.Providers[id] = provider
				}
				route := s.Routes[routeSlug]
				route.Operations = []string{"search"}
				for i := range route.Targets {
					route.Targets[i].Timeout = cmp.Or(tc.timeout, route.Targets[i].Timeout)
				}
				s.Routes[routeSlug] = route
			})
			var second atomic.Int64
			h.mock.set("a", tc.provider)
			h.mock.set("b", func(w http.ResponseWriter, r *http.Request) {
				second.Add(1)
				providerReply(http.StatusOK, nil, found)(w, r)
			})
			started := time.Now()
			resp := h.do(t.Context(), http.MethodPost, "/v1/search", fullKey, []byte(`{"query":"test","max_results":1}`), map[string]string{"X-OLP-Route": routeSlug})
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if elapsed := time.Since(started); tc.timeout > 0 && elapsed > routeDeadline/2 {
				t.Fatalf("a provider silent past its %dms target timeout held the caller for %v", tc.timeout, elapsed)
			}

			code := ""
			if found := replyErrorCode.FindSubmatch(raw); found != nil {
				code = string(found[1])
			}
			if resp.StatusCode != tc.status || code != tc.code {
				t.Fatalf("reply = %d %q, want %d %q: %.300s", resp.StatusCode, code, tc.status, tc.code, raw)
			}
			if tc.code == "" && !strings.Contains(string(raw), "https://example.com/found") {
				t.Fatalf("the caller did not get the result: %.300s", raw)
			}
			if final := resp.Header.Get("X-Should-Retry") == "false"; final != tc.final {
				t.Fatalf("the reply told the caller not to retry = %t, want %t", final, tc.final)
			}
			if asked := second.Load() == 1; asked != (len(tc.attempts) == 2) {
				t.Fatalf("the second provider was asked %d times after %s", second.Load(), name)
			}

			env := h.sink.last(t)
			seen := make([]unaryAttemptSeen, len(env.Attempts))
			for i, attempt := range env.Attempts {
				seen[i] = unaryAttemptSeen{attempt.Class, attempt.Status, attempt.BillingUncertain}
			}
			if !slices.Equal(seen, tc.attempts) {
				t.Fatalf("attempts = %+v, want %+v", seen, tc.attempts)
			}
			if got := cmp.Or(env.Attempts[0].RetryAfter, new(time.Duration)); *got != tc.retryAfter {
				t.Fatalf("the first attempt recorded a provider wait of %v, want %v", *got, tc.retryAfter)
			}
		})
	}
}

func TestStagedBodyFailureAttribution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		body   io.Reader
		closed bool
		local  bool
	}{
		{"provider body breaks", iotest.ErrReader(errors.New("connection reset")), false, false},
		{"spool is unavailable", strings.NewReader("content"), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Config{})
			spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = spool.Close() })
			if tc.closed {
				if err := spool.Close(); err != nil {
					t.Fatal(err)
				}
			}
			x := &Run{Identity: Identity{id: uuid.NewString(), startedAt: time.Now(), release: h.rt.release}.identify(wire.File, "", "", ""), Caller: Principal{actor: "api_key_resource", keyID: h.keyID}}
			response := &PinnedResponse{
				Response: &http.Response{Body: io.NopCloser(tc.body)},
				Exchange: h.gateway.Retained.beginPinned(t.Context(), x, testPinnedTarget(h, 0), http.MethodGet),
			}
			if _, err := response.StageBody(t.Context(), spool, "file-content", "application/octet-stream", 64); err == nil {
				t.Fatal("staging succeeded")
			}
			if fact := x.Accounting.facts[0]; fact.Class != ClassProtocol || fact.LocalRefusal != tc.local {
				t.Fatalf("got class %q local %v, want local %v", fact.Class, fact.LocalRefusal, tc.local)
			}
		})
	}
}

func TestResponsesStreamErrorDelivery(t *testing.T) {
	t.Parallel()

	const responsesReq = `{"model":"` + routeSlug + `","input":"hi","stream":true}`
	const createdEvent = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"model-a\",\"status\":\"in_progress\",\"output\":[]}}\n\n"
	const completedEvent = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_2\",\"object\":\"response\",\"model\":\"model-b\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":3,\"total_tokens\":5}}}\n\n"

	newResponsesHarness := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t, Config{})
		h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
			for _, provider := range []routing.Provider{a, b} {
				provider.ProfileID = "compatible-responses"
				snapshot.Providers[provider.ID] = provider
			}
		})
		return h
	}

	t.Run("committed upstream event: error emits one flat redacted frame", func(t *testing.T) {
		t.Parallel()
		h := newResponsesHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, createdEvent)
			_, _ = io.WriteString(w, `event: error`+"\n"+`data: {"type":"error","code":"model_overloaded","message":"failed using `+secretA+`","param":"input","sequence_number":2}`+"\n\n")
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(responsesReq), nil)
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", resp.StatusCode, raw)
		}
		body := string(raw)
		if strings.Contains(body, secretA) {
			t.Fatalf("provider secret leaked in stream body: %s", body)
		}
		if count := strings.Count(body, "event: error\n"); count != 1 {
			t.Fatalf("event: error count = %d, want 1; body = %q", count, body)
		}
		_, after, found := strings.Cut(body, "event: error\ndata: ")
		if !found {
			t.Fatalf("missing event: error frame in %q", body)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &payload); err != nil {
			t.Fatalf("invalid error JSON %q: %v", after, err)
		}
		if _, nested := payload["error"]; nested {
			t.Fatalf("expected flat ResponseErrorEvent, got nested: %v", payload)
		}
		if payload["type"] != "error" || payload["code"] != "model_overloaded" || payload["param"] != "input" {
			t.Fatalf("unexpected error payload: %v", payload)
		}
		seq, ok := payload["sequence_number"].(float64)
		if !ok || seq != 1 {
			t.Fatalf("sequence_number = %v (%T), want 1", payload["sequence_number"], payload["sequence_number"])
		}
		msg, _ := payload["message"].(string)
		if !strings.Contains(msg, "failed using") || strings.Contains(msg, secretA) {
			t.Fatalf("unexpected redacted message: %q", msg)
		}
	})

	t.Run("committed upstream event: error advances sequence_number past prior events", func(t *testing.T) {
		t.Parallel()
		h := newResponsesHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"model-a\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
			_, _ = io.WriteString(w, "event: response.in_progress\ndata: {\"type\":\"response.in_progress\",\"sequence_number\":3,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"model-a\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
			_, _ = io.WriteString(w, `event: error`+"\n"+`data: {"type":"error","code":"model_overloaded","message":"upstream failed","param":"input","sequence_number":4}`+"\n\n")
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(responsesReq), nil)
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", resp.StatusCode, raw)
		}
		body := string(raw)
		_, after, found := strings.Cut(body, "event: error\ndata: ")
		if !found {
			t.Fatalf("missing event: error frame in %q", body)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &payload); err != nil {
			t.Fatalf("invalid error JSON %q: %v", after, err)
		}
		seq, ok := payload["sequence_number"].(float64)
		if !ok || seq != 4 {
			t.Fatalf("sequence_number = %v (%T), want 4", payload["sequence_number"], payload["sequence_number"])
		}
	})

	t.Run("pre-commit retryable event: error fails over without committing 200", func(t *testing.T) {
		t.Parallel()
		h := newResponsesHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `event: error`+"\n"+`data: {"type":"error","code":"server_error","message":"temporary failure","param":null}`+"\n\n")
		})
		h.mock.set("b", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, completedEvent)
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(responsesReq), nil)
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"recovered"`) {
			t.Fatalf("expected failover to succeed, got %d %s", resp.StatusCode, raw)
		}
		if strings.Contains(string(raw), "event: error\n") {
			t.Fatalf("unexpected error frame in recovered stream: %s", raw)
		}
		if h.mock.count("a") != 1 || h.mock.count("b") != 1 {
			t.Fatalf("provider calls = a:%d b:%d, want 1 and 1", h.mock.count("a"), h.mock.count("b"))
		}
	})

	t.Run("pre-commit non-retryable event: error returns HTTP error envelope", func(t *testing.T) {
		t.Parallel()
		h := newResponsesHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `event: error`+"\n"+`data: {"type":"error","code":"invalid_request_error","message":"bad input","param":"input"}`+"\n\n")
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(responsesReq), nil)
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", resp.StatusCode, raw)
		}
		var envelope struct {
			Error struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("expected nested JSON error envelope, got %q: %v", raw, err)
		}
		if envelope.Error.Message != "bad input" {
			t.Fatalf("error envelope = %+v, want message 'bad input'", envelope.Error)
		}
		if h.mock.count("b") != 0 {
			t.Fatalf("non-retryable error unexpectedly failed over to provider b")
		}
	})

	t.Run("committed response.failed preserves redacted lifecycle frame without duplicate event: error", func(t *testing.T) {
		t.Parallel()
		h := newResponsesHarness(t)
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, createdEvent)
			_, _ = io.WriteString(w, `event: response.failed`+"\n"+`data: {"type":"response.failed","response":{"id":"resp_1","object":"response","model":"model-a","status":"failed","output":[],"error":{"code":"server_error","message":"failed with `+secretA+`"}}}`+"\n\n")
		})
		resp := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(responsesReq), nil)
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
		}
		if !strings.Contains(body, "event: response.failed\n") {
			t.Fatalf("missing event: response.failed in %q", body)
		}
		if strings.Contains(body, "event: error\n") {
			t.Fatalf("unexpected duplicate event: error after response.failed in %q", body)
		}
		if strings.Contains(body, secretA) {
			t.Fatalf("provider secret leaked in response.failed frame: %q", body)
		}
	})
}

func TestAttributionSelectorRouting(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Config{})
	h.rt.mu.Lock()
	key := h.rt.keys[fullKey]
	key.Policy.AllowedAttributionKeys = []string{"tier"}
	h.rt.keys[fullKey] = key

	pinnedKey := "olp_pinned_eu_key"
	euAuth := key
	euAuth.ID = uuid.NewString()
	euAuth.Policy.AllowedAttributionKeys = []string{"tier"}
	euAuth.Policy.AttributionDefaults = map[string]string{"env": "eu"}
	h.rt.keys[pinnedKey] = euAuth
	h.rt.mu.Unlock()

	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		delegated := route
		delegated.ID = uuid.NewString()
		delegated.Slug = "eu-route"
		delegated.Targets = []routing.Target{route.Targets[1]}
		delegated.Selectors = nil
		s.Routes[delegated.Slug] = delegated

		route.Targets[0].Tags = []string{"budget"}
		route.Targets[1].Tags = []string{"premium"}
		route.Selectors = []routing.Selector{
			{ID: "enterprise", When: routing.Predicate{Attribution: map[string][]string{"tier": {"enterprise"}}}, Tags: []string{"premium"}},
			{ID: "eu_pinned", When: routing.Predicate{Attribution: map[string][]string{"env": {"eu"}}}, Route: delegated.Slug},
		}
		s.Routes[routeSlug] = route
	})

	// 1. Header attribution steers enterprise request to premium target (provider b).
	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(entryChat), map[string]string{
		"X-OLP-Attribution": `{"tier":"enterprise"}`,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || h.mock.count("b") != 1 || h.mock.count("a") != 0 {
		t.Fatalf("enterprise attribution: status=%d calls a=%d b=%d, want 200 and b=1", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
	}

	// 2. Key-pinned attribution default steers without caller header to premium target (provider b).
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", pinnedKey, []byte(entryChat), nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || h.mock.count("b") != 2 || h.mock.count("a") != 0 {
		t.Fatalf("pinned attribution: status=%d calls a=%d b=%d, want 200 and b=2", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
	}

	// 3. Unmatched attribution falls through to all targets (highest priority target a).
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(entryChat), map[string]string{
		"X-OLP-Attribution": `{"tier":"free"}`,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || h.mock.count("a") != 1 || h.mock.count("b") != 2 {
		t.Fatalf("unmatched attribution: status=%d calls a=%d b=%d, want 200 and a=1", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
	}
}
