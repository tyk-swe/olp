package code

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/sessions"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	providerconfig "github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type runnerRuntime struct {
	fakeRuntime
	rel *release.Release
}

func (r *runnerRuntime) Release() *release.Release { return r.rel }

type memoryRunner struct {
	t           *testing.T
	id          code.Adapter
	reply       *http.Response
	calls       int
	authorized  bool
	denial      error
	checkGemini func(http.Header, []byte)
}

func (m *memoryRunner) AuthorizeRunner(_ context.Context, account code.Account, dispatch code.Dispatch, revision string) error {
	if account.ID != "runner" || account.Principal != "principal" || account.CredentialID != "" || revision != "revision" || dispatch != (code.Dispatch{Adapter: m.id, Protocol: code.ProtocolChat, ClientPath: "v1/chat/completions"}) {
		m.t.Errorf("unexpected authorization %v %v %q", account, dispatch, revision)
	}
	if m.denial != nil {
		return m.denial
	}
	m.authorized = true
	return nil
}

func (m *memoryRunner) FetchRunner(_ context.Context, attempt code.Attempt, protocol code.Protocol, session string, headers http.Header, body []byte) (*http.Response, error) {
	m.calls++
	if !m.authorized || attempt.ID != "attempt" || attempt.AccountID != "runner" || attempt.Model != "native" || protocol != code.ProtocolChat || session != "root" {
		m.t.Errorf("unexpected dispatch %+v %s %s", attempt, protocol, session)
	}
	for name, values := range headers {
		if name != "Content-Type" && name != "Accept" || strings.Contains(strings.Join(values, ","), "private") {
			m.t.Errorf("unsafe header %s %v", name, values)
		}
	}
	if m.checkGemini != nil {
		m.checkGemini(headers, body)
		return m.reply, nil
	}
	var request struct {
		Model    string
		Messages []struct{ Content string }
	}
	if headers.Get("Content-Type") != "application/json" || json.Unmarshal(body, &request) != nil || request.Model != "native" || len(request.Messages) != 1 || request.Messages[0].Content != "hello" {
		m.t.Errorf("unexpected runner request %s %v", body, headers)
	}
	return m.reply, nil
}

func subscriberHandler(t *testing.T, runner *memoryRunner) (http.Handler, *fakeCodeLedger, *runnerRuntime) {
	t.Helper()
	route := code.Route{ID: "route", ProjectID: "project", Slug: "code", PoolID: "pool", Enabled: true, RevisionID: "revision", Revision: 1, PublishedAt: new(time.Now()), Models: []string{"native"}, Translation: true, ModelRewriting: true, Aliases: map[string]string{"public": "native"}, InitialRecoveryAttempts: 2}

	config := routing.Configuration{Identity: providerconfig.Identity[string]{Kind: adapter.RunnerKind, AuthMode: adapter.RunnerAuth, ProfileID: string(runner.id)}}
	rel, err := release.NewRelease("", 0, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString()}, CodeRoutes: map[string]code.Route{"code": route}, CodeConnections: map[string]routing.Configuration{"revision:runner": config}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := codeKeyFixture{authority: authority.Authority{ID: "key", ProjectID: &route.ProjectID, Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}}
	ledger := &fakeCodeLedger{admitPermit: sessions.Permit{
		Authority: key.authority, Account: code.Account{ID: "runner", ProviderID: "runner", Principal: "principal", ProjectID: "project", Enabled: true},
		Pin:     code.Pin{AccountID: "runner", Principal: "principal", TargetModel: "native"},
		Binding: code.Binding{ID: "child", RootID: "root"},
		Attempt: code.Attempt{ID: "attempt", AccountID: "runner", BindingID: "child", RouteRevisionID: "revision", Model: "native"},
	}}
	runtime := &runnerRuntime{rel: rel}
	f := New(Dependencies{Services: Services{Ledger: ledger, Runner: runner}, Runtime: runtime, Gate: ingress.NewGate(key, concurrency.NewPool(1), nil, 0, time.Now)})
	mux := http.NewServeMux()
	f.Register(mux)
	return mux, ledger, runtime
}

func subscriberRequest(t *testing.T, ctx context.Context, path, model string, stream bool) *http.Request {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := fmt.Fprintf(writer, `{"model":%q,"messages":[{"role":"user","content":"hello"}],"max_tokens":10,"stream":%t}`, model, stream); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/code/code/"+path+"?key=private", &compressed)
	r.Header = http.Header{"Content-Encoding": {"gzip"}, "Authorization": {"Bearer private"}, "Cookie": {"private"}, "X-Opencode-Session-Id": {"private"}, "User-Agent": {"private"}, "Accept": {"private"}}
	return r
}

func runSubscriber(t *testing.T, ctx context.Context, path, model string, status int, media string, body io.ReadCloser) (*httptest.ResponseRecorder, *fakeCodeLedger) {
	t.Helper()
	id, _ := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolChat)
	runner := &memoryRunner{t: t, id: id, reply: &http.Response{
		StatusCode: status, Body: body,
		Header:  http.Header{"Content-Type": {media}, "X-Plugin": {"private"}, "Set-Cookie": {"private"}},
		Trailer: http.Header{"X-Plugin": {"private"}},
	}}
	mux, ledger, runtime := subscriberHandler(t, runner)
	r := subscriberRequest(t, ctx, path, model, strings.HasPrefix(media, "text/event-stream"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if runner.calls != 1 || ledger.confirmations != 0 || len(runtime.refusedCreds) != 0 || len(ledger.settlements) != 1 || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("calls %d, confirmations %d, refused %v, settlements %v, response %d %s", runner.calls, ledger.confirmations, runtime.refusedCreds, ledger.settlements, w.Code, w.Body)
	}
	for name, values := range w.Header() {
		if strings.Contains(strings.Join(values, ","), "private") || strings.Contains(name, "Plugin") {
			t.Fatalf("leaked header %s %v", name, values)
		}
	}
	return w, ledger
}

func TestRunnerSubscriber(t *testing.T) {
	const reply = `{"model":"native","choices":[{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	for _, tc := range []struct {
		name, model, media, body string
		status                   int
		known                    bool
	}{
		{"compressed", "native", "application/json", reply, 200, true},
		{"stream alias", "public", "text/event-stream; charset=utf-8", "data: " + reply + "\n\ndata: [DONE]\n\n", 200, true},
		{"truncated", "native", "text/event-stream", "data: " + reply + "\n\n", 200, false},
		{"unknown", "native", "application/json", `{"choices":[{"finish_reason":"stop"}]}`, 200, false},
		{"rejected", "native", "application/json", `{"error":"private"}`, 401, false},
		{"limited", "native", "application/json", `{"error":"private"}`, 429, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, ledger := runSubscriber(t, t.Context(), "v1/chat/completions", tc.model, tc.status, tc.media, io.NopCloser(strings.NewReader(tc.body)))
			total := ledger.settlements[0].Total
			if w.Code != tc.status || (total != nil) != tc.known || total != nil && *total != 5 {
				t.Fatalf("response %d %s, usage %+v", w.Code, w.Body, ledger.settlements)
			}
			if tc.model == "public" && (!w.Flushed || !strings.Contains(w.Body.String(), `"model":"public"`) || !strings.Contains(w.Body.String(), "[DONE]")) {
				t.Fatalf("stream %s", w.Body)
			}
		})
	}
	t.Run("embedded JSON error", func(t *testing.T) {
		t.Parallel()
		body := `{"error":{"type":"api_error","message":"private runner exception"}}`
		w, ledger := runSubscriber(t, t.Context(), "v1/chat/completions", "native", 200, "application/json", io.NopCloser(strings.NewReader(body)))
		if w.Code != 502 || !strings.Contains(w.Body.String(), "code_upstream_invalid") || ledger.settlements[0].Total != nil {
			t.Fatalf("response %d %s, usage %+v", w.Code, w.Body, ledger.settlements)
		}
	})
	const prefix = ": keepalive\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\n"
	for _, tc := range []struct{ name, failure string }{
		{"error type", "data: {\"type\":\"error\",\"message\":\"private runner exception\"}\n\n"},
		{"nested error", "data: {\"response\":{\"error\":{\"message\":\"private runner exception\"}}}\n\n"},
		{"named error", "event: error\r\ndata: {\"message\":\"private runner exception\"}\r\n\r\n"},
		{"trailing event field", "data: {\"message\":\"private runner exception\"}\nevent:error\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := prefix + tc.failure + "data: " + reply + "\n\ndata: [DONE]\n\n"
			w, ledger := runSubscriber(t, t.Context(), "v1/chat/completions", "native", 200, "text/event-stream", io.NopCloser(strings.NewReader(body)))
			last := ledger.outcomes[len(ledger.outcomes)-1]
			if w.Code != 200 || !w.Flushed || w.Body.String() != prefix || ledger.settlements[0].Total != nil || last.Kind != "interrupted" {
				t.Fatalf("response %d %s, usage %+v, outcome %+v", w.Code, w.Body, ledger.settlements, last)
			}
		})
	}
}

func TestRunnerCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := &stalledRejectionBody{prefix: strings.NewReader("data: {\"choices\":[],\"usage\":{\"total_tokens\":5}}\n\n"), waiting: make(chan struct{}), closed: make(chan struct{})}
	go func() {
		select {
		case <-body.waiting:
			cancel()
		case <-ctx.Done():
			return
		}
		select {
		case <-body.closed:
		case <-time.After(3 * time.Second):
			t.Error("runner response left open")
			_ = body.Close()
		}
	}()
	w, ledger := runSubscriber(t, ctx, "v1/chat/completions", "native", 200, "text/event-stream", body)
	last := ledger.outcomes[len(ledger.outcomes)-1]
	if !w.Flushed || ledger.settlements[0].Total != nil || last.Origin != "client" || last.Kind != "canceled" {
		t.Fatalf("stream %s, usage %+v, outcome %+v", w.Body, ledger.settlements, last)
	}
}

func TestRunnerTranslation(t *testing.T) {
	t.Parallel()
	const reply = `{"id":"completion","model":"native","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	w, ledger := runSubscriber(t, t.Context(), "v1/messages", "public", 200, "application/json", io.NopCloser(strings.NewReader(reply)))
	total := ledger.settlements[0].Total
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"type":"message"`) || !strings.Contains(w.Body.String(), `"model":"public"`) || !strings.Contains(w.Body.String(), "world") || total == nil || *total != 5 {
		t.Fatalf("translation %d %s, usage %+v", w.Code, w.Body, ledger.settlements)
	}
}

func TestRunnerDeniedBeforeDispatch(t *testing.T) {
	t.Parallel()
	id, _ := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolChat)
	runner := &memoryRunner{t: t, id: id, denial: errors.New("private")}
	mux, ledger, _ := subscriberHandler(t, runner)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, subscriberRequest(t, t.Context(), "v1/chat/completions", "native", false))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "code_account_unavailable") || strings.Contains(w.Body.String(), "private") || runner.calls != 0 || len(ledger.settlements) != 0 {
		t.Fatalf("denied request %d %s, calls %d, settlements %v", w.Code, w.Body, runner.calls, ledger.settlements)
	}
}

type paidRunnerSink struct{ event events.Envelope }

func (s *paidRunnerSink) Terminal(event events.Envelope) { s.event = event }

func TestPaidRunnerSettlement(t *testing.T) {
	const reply = `{"id":"completion","model":"native","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	const chunk = "data: " + reply + "\n\n"
	for _, tc := range []struct {
		name, model, media, body string
		status                   int
		success                  bool
	}{
		{"compressed", "native", "application/json", reply, 200, true},
		{"alias", "public", "text/event-stream", chunk + "data: [DONE]\n\n", 200, true},
		{"truncated", "native", "text/event-stream", chunk, 200, false},
		{"named error", "native", "text/event-stream", chunk + "event: error\ndata: {\"message\":\"private\"}\n\n" + chunk + "data: [DONE]\n\n", 200, false},
		{"stream error", "native", "text/event-stream", chunk + "data: {\"error\":\"private\"}\n\n", 200, false},
		{"rejected", "native", "application/json", `{"error":"private"}`, 401, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &memoryRunner{t: t, authorized: true, reply: &http.Response{
				StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.media}, "X-Plugin": {"private"}},
				Body: io.NopCloser(strings.NewReader(tc.body)),
			}}
			ledger, runtime, sink := &fakeCodeLedger{}, &fakeRuntime{}, &paidRunnerSink{}
			f := New(Dependencies{Services: Services{Ledger: ledger, Runner: runner}, Runtime: runtime, Sink: sink})
			rel, err := release.NewRelease("", 0, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString()}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			permit := sessions.PaidPermit{Attempt: code.Attempt{ID: "attempt", Model: "native"}, RootID: "root"}
			a := &paidAttempt{
				forwarder: f, runner: newPaidRunner(code.PaidTarget{RunnerID: "runner"}, permit), attemptID: permit.Attempt.ID,
				model: "native", publicModel: tc.model, family: codeFamily(code.ProtocolChat), observer: codewire.NewChat(1),
				release: rel, started: time.Now(), stream: tc.media == "text/event-stream",
				slot:  routing.Slot{ID: "billing", CredentialID: new("credential"), CredentialVersion: new(1)},
				price: rates.NewRoutingPrice(rates.RoutingPrice{}),
			}
			r := subscriberRequest(t, t.Context(), "v1/chat/completions", tc.model, a.stream)
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			body, err := codewire.Decode(raw, "gzip", codewire.MaxBody)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			failure := a.execute(w, codeRequest{r: r, inbound: codeIngress{protocol: code.ProtocolChat}, raw: raw, body: body})
			a.finish(r.Context())
			if tc.status >= 400 {
				if refusal, ok := errors.AsType[*code.Refusal](failure); !ok || refusal.Status != tc.status || refusal.Code != "code_upstream_rejected" {
					t.Fatalf("rejection %v", failure)
				}
			} else if failure != nil || w.Code != tc.status || !strings.Contains(w.Body.String(), tc.model) {
				t.Fatalf("response %d %s, error %v", w.Code, w.Body, failure)
			}
			if runner.calls != 1 || len(runtime.refusedCreds) != 0 || w.Header().Get("X-Plugin") != "" || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("calls %d, refresh %v, response %v %s", runner.calls, runtime.refusedCreds, w.Header(), w.Body)
			}
			if len(ledger.settlements) != 1 || len(sink.event.Attempts) != 1 {
				t.Fatalf("settlements %v, event %+v", ledger.settlements, sink.event)
			}
			fact, total := sink.event.Attempts[0], ledger.settlements[0].Total
			if fact.SlotID != "billing" || (sink.event.Outcome == "success") != tc.success || fact.UsageComplete != tc.success || fact.BillingUncertain == tc.success || (total != nil) != tc.success || total != nil && *total != 5 {
				t.Fatalf("settlement %+v, event %+v", ledger.settlements, sink.event)
			}
		})
	}
}

func TestGeminiRunnerRequiresTranslation(t *testing.T) {
	t.Parallel()
	id, ok := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolGemini)
	if !ok || adapter.RunnerProtocol(id) != code.ProtocolGemini {
		t.Fatal(id)
	}
	vendor, found := adapter.Lookup(id)
	if !found || len(adapter.RouteClients(code.Route{}, vendor)) != 0 {
		t.Fatal(vendor)
	}
	for _, tc := range []struct {
		client, path string
		protocol     code.Protocol
	}{
		{adapter.ClientOpenCode, "v1/chat/completions", code.ProtocolChat},
		{adapter.ClientClaudeCode, "v1/messages", code.ProtocolMessages},
		{adapter.ClientCodex, "responses", code.ProtocolResponses},
	} {
		if _, enabled := adapter.RouteEndpoint(code.Route{}, vendor, tc.path, "native"); enabled {
			t.Fatalf("served %s without translation", tc.path)
		}
		route := code.Route{Translation: true}
		protocol, available := adapter.RouteClientProtocol(route, vendor, tc.client, "native")
		endpoint, served := adapter.RouteEndpoint(route, vendor, tc.path, "native")
		if !available || protocol != tc.protocol || !served || endpoint.Protocol != code.ProtocolChat || !endpoint.Supports(adapter.HTTP) || endpoint.Supports(adapter.WebSocket) {
			t.Fatalf("%s got %s %+v", tc.client, protocol, endpoint)
		}
	}
}

func TestGeminiRunnerTranslation(t *testing.T) {
	const reply = `{"responseId":"reply","modelVersion":"backend","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"lookup","args":{"q":"test"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`
	for _, tc := range []struct {
		name, media, body string
		status            int
	}{
		{"unary", "application/json", reply, 200},
		{"stream", "text/event-stream", "data: " + reply + "\n\n", 200},
		{"rejected", "application/json", `{"error":{"message":"private"}}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, _ := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolGemini)
			runner := &memoryRunner{
				t: t, id: id,
				reply: &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.media}}, Body: io.NopCloser(strings.NewReader(tc.body))},
				checkGemini: func(headers http.Header, body []byte) {
					doc, err := oif.ParseJSON(body, oif.Limits{})
					if err != nil || headers.Get("Accept") != tc.media {
						t.Fatalf("request %s %v", body, headers)
					}
					text, _ := doc.Lookup("/contents/0/parts/0/text")
					tool, _ := doc.Lookup("/tools/0/functionDeclarations/0/name")
					if text.Raw() != `"hello"` || tool.Raw() != `"lookup"` {
						t.Errorf("missing message or tool in %s", body)
					}
					for _, path := range []string{"/model", "/request", "/project", "/stream"} {
						if _, present := doc.Lookup(path); present {
							t.Errorf("unexpected %s in %s", path, body)
						}
					}
				},
			}
			mux, ledger, _ := subscriberHandler(t, runner)
			stream := tc.media == "text/event-stream"
			body := fmt.Sprintf(`{"model":"public","messages":[{"role":"user","content":"hello"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}],"stream":%t}`, stream)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/code/code/v1/chat/completions", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer private")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			got := w.Body.String()
			if runner.calls != 1 || w.Code != tc.status || len(ledger.settlements) != 1 || strings.Contains(got, "private") {
				t.Fatalf("calls %d status %d body %s settlements %+v", runner.calls, w.Code, got, ledger.settlements)
			}
			total := ledger.settlements[0].Total
			if tc.status != 200 {
				if total != nil || !strings.Contains(got, "code_upstream_rejected") {
					t.Fatalf("rejection %s usage %v", got, total)
				}
				return
			}
			if total == nil || *total != 5 || !strings.Contains(got, `"model":"public"`) || !strings.Contains(got, `"finish_reason":"tool_calls"`) || !strings.Contains(got, `"name":"lookup"`) || !strings.Contains(got, `"arguments":"{\"q\":\"test\"}"`) || strings.Contains(got, "[DONE]") != stream {
				t.Fatalf("translation %s usage %+v", got, ledger.settlements)
			}
		})
	}
}
