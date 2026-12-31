package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go/eventstream"
	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type testRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (rt testRuntime) Release() *release.Release { return rt.installed }

func (testRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456","session_token":"provider-secret"}`), 1, nil
}

func (testRuntime) GrantGeneration(string) int64           { return 0 }
func (testRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }

func (testRuntime) RoutingInputs() *signals.Inputs { return nil }

func localProvider(t *testing.T, handler http.HandlerFunc) (kernel.Assembly, *kernel.Pin) {
	t.Helper()
	k, pin, _ := localProviderWithSink(t, handler)
	return k, pin
}

type recordingSink struct {
	envelopes []events.Envelope
}

func (s *recordingSink) Terminal(env events.Envelope) {
	s.envelopes = append(s.envelopes, env)
}

func localProviderWithSink(t *testing.T, handler http.HandlerFunc) (kernel.Assembly, *kernel.Pin, *recordingSink) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	credential := uuid.NewString()
	slot := routing.Slot{Name: "default", ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: new(1)}
	provider := routing.Provider{
		Name: "local", ID: uuid.NewString(), Enabled: true, RevisionID: uuid.NewString(),
		ActiveCredential: &credential, Slots: []routing.Slot{slot},
		Identity: config.Identity[string]{
			Kind: "bedrock", ProfileID: "bedrock-invoke", ProfileRevision: connectors.ProfileRevision,
			Endpoint: server.URL + "/v1", CloudRegion: "us-east-1", AuthMode: "static",
		},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{provider.ID: provider},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	sink := &recordingSink{}
	k := kernel.New(kernel.Options{
		Runtime: testRuntime{installed: installed}, Log: slog.New(slog.DiscardHandler),
		Getenv: func(string) string { return "" }, Egress: policy, Sink: sink,
	}, kernel.Config{MaxResponseBytes: 4096})
	target := routing.Target{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "fixture", Weight: 1, Timeout: 5000, RoutingID: uuid.NewString()}
	return k, &kernel.Pin{Binding: pinned.Binding{Provider: provider, Slot: slot, Model: target.ProviderModel, Target: target}}, sink
}

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func chunk(t *testing.T, raw string) []byte {
	t.Helper()
	var buf bytes.Buffer
	msg := eventstream.Message{Payload: kernel.MustJSON(map[string][]byte{"bytes": []byte(raw)})}
	msg.Headers.Set(":message-type", eventstream.StringValue("event"))
	msg.Headers.Set(":event-type", eventstream.StringValue("chunk"))
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInvokeStream(t *testing.T) {
	t.Parallel()
	start := chunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":4}}}`)
	delta := chunk(t, `{"type":"message_delta","usage":{"output_tokens":3}}`)
	stop := chunk(t, `{"type":"message_stop"}`)
	failure := chunk(t, `{"type":"error","error":{"message":"rejected provider-secret"}}`)
	metricsDelta := chunk(t, `{"type":"message_delta","usage":{"output_tokens":3},"amazon-bedrock-invocationMetrics":{"inputTokenCount":4,"outputTokenCount":3}}`)
	for _, tc := range []struct {
		name     string
		frames   [][]byte
		class    string
		complete bool
	}{
		{"complete", [][]byte{start, delta, stop}, kernel.ClassSuccess, true},
		{"missing final usage", [][]byte{start, stop}, kernel.ClassSuccess, false},
		{"missing stop", [][]byte{start, delta}, kernel.ClassProtocol, false},
		{"metrics without stop", [][]byte{start, metricsDelta}, kernel.ClassProtocol, false},
		{"truncated", [][]byte{start, delta[:8]}, kernel.ClassProtocol, false},
		{"provider failure", [][]byte{failure, stop}, kernel.ClassUpstreamServer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/model/fixture/invoke-with-response-stream" || r.Header.Get("Accept") != "application/vnd.amazon.eventstream" {
					t.Errorf("stream request %s %s %v", r.Method, r.URL, r.Header)
				}
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				_, _ = w.Write(bytes.Join(tc.frames, nil))
			})
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
			tr.answer(t.Context(), pin, []byte("{}"))
			fact := x.Accounting.LastAttemptFact()
			if w.Code != 200 || !w.Flushed || fact == nil || !fact.Committed || fact.Class != tc.class || fact.UsageComplete != tc.complete {
				t.Fatalf("status %d attempt %+v body %q", w.Code, fact, w.Body)
			}
			if tc.complete && (fact.Usage == nil || fact.Usage.InputTokens != 4 || fact.Usage.OutputTokens != 3 || fact.Usage.TotalTokens != 7) {
				t.Fatalf("usage %+v", fact.Usage)
			}
			if tc.class == kernel.ClassUpstreamServer {
				msg, err := awsframe.ReadEvent(w.Body, 4096)
				if err != nil {
					t.Fatal(err)
				}
				var envelope struct{ Bytes []byte }
				if err := json.Unmarshal(msg.Payload, &envelope); err != nil || !json.Valid(envelope.Bytes) {
					t.Fatalf("invalid exception %s err %v", msg.Payload, err)
				}
				if !bytes.Contains(envelope.Bytes, []byte("rejected")) || bytes.Contains(envelope.Bytes, []byte("provider-secret")) || w.Body.Len() != 0 {
					t.Fatalf("failure %s trailing %d", envelope.Bytes, w.Body.Len())
				}
				return
			}
			for _, frame := range tc.frames {
				if len(frame) < 12 {
					continue
				}
				msg, err := awsframe.ReadEvent(w.Body, 4096)
				want, decodeErr := awsframe.ReadEvent(bytes.NewReader(frame), 4096)
				if err != nil || decodeErr != nil || !bytes.Equal(msg.Payload, want.Payload) || msg.Headers.Get(":event-type") != eventstream.StringValue("chunk") {
					t.Fatalf("frame %s %v %v", msg.Payload, err, decodeErr)
				}
			}
			if tc.class == kernel.ClassProtocol {
				exc, err := awsframe.ReadEvent(w.Body, 4096)
				if err != nil {
					t.Fatalf("expected trailing EventStream exception frame: %v", err)
				}
				if exc.Headers.Get(":message-type") != eventstream.StringValue("exception") ||
					exc.Headers.Get(":content-type") != eventstream.StringValue("application/json") ||
					exc.Headers.Get(":exception-type") != eventstream.StringValue("internalServerException") {
					t.Fatalf("unexpected exception headers: %+v", exc.Headers)
				}
			}
			if w.Body.Len() != 0 {
				t.Fatalf("extra bytes %q", w.Body)
			}
		})
	}
}

func encodeEventStreamMessage(t *testing.T, msg eventstream.Message) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInvokeStreamPreCommitFailures(t *testing.T) {
	t.Parallel()
	delta := chunk(t, `{"type":"message_delta","usage":{"output_tokens":3}}`)
	invalidEvent := chunk(t, `{not-json`)
	invalidUsage := chunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":-1}}}`)
	redactionFailMsg := eventstream.Message{Payload: []byte(`{"message":"failed"}`)}
	redactionFailMsg.Headers.Set(":message-type", eventstream.StringValue("exception"))
	redactionFailMsg.Headers.Set("trace-provider-secret", eventstream.StringValue("val"))
	redactionFail := encodeEventStreamMessage(t, redactionFailMsg)

	cases := []struct {
		name string
		body []byte
	}{
		{name: "immediate EOF", body: nil},
		{name: "truncated before first frame", body: delta[:8]},
		{name: "invalid event before first frame", body: invalidEvent},
		{name: "invalid usage before first frame", body: invalidUsage},
		{name: "redaction failure before first frame", body: redactionFail},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin, sink := localProviderWithSink(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				_, _ = w.Write(tc.body)
			})
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
			tr.answer(t.Context(), pin, []byte("{}"))

			if w.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502 (body=%q)", w.Code, w.Body.String())
			}
			if got := w.Header().Get("X-Amzn-Errortype"); got != "InternalServerException" {
				t.Fatalf("X-Amzn-Errortype = %q, want InternalServerException", got)
			}
			if got := w.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			var errBody map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &errBody); err != nil {
				t.Fatalf("invalid JSON error body %q: %v", w.Body.String(), err)
			}
			if errBody["code"] != "upstream_error" {
				t.Fatalf("error code = %v, want upstream_error", errBody["code"])
			}
			if len(sink.envelopes) != 1 {
				t.Fatalf("envelopes = %d, want 1", len(sink.envelopes))
			}
			env := sink.envelopes[0]
			if env.Committed || env.Status != http.StatusBadGateway {
				t.Fatalf("settlement Committed=%v Status=%d, want false/502", env.Committed, env.Status)
			}
			if len(env.Attempts) != 1 || env.Attempts[0].Committed {
				t.Fatalf("attempt facts = %+v, want 1 uncommitted attempt", env.Attempts)
			}
		})
	}
}

func TestInvokeStreamMidStreamFailures(t *testing.T) {
	t.Parallel()
	start := chunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":4}}}`)
	invalidEvent := chunk(t, `{not-json`)
	invalidUsage := chunk(t, `{"type":"message_delta","usage":{"output_tokens":-1}}`)
	redactionFailMsg := eventstream.Message{Payload: []byte(`{"message":"failed"}`)}
	redactionFailMsg.Headers.Set(":message-type", eventstream.StringValue("exception"))
	redactionFailMsg.Headers.Set("trace-provider-secret", eventstream.StringValue("val"))
	redactionFail := encodeEventStreamMessage(t, redactionFailMsg)

	cases := []struct {
		name   string
		frames [][]byte
	}{
		{name: "invalid event after commit", frames: [][]byte{start, invalidEvent}},
		{name: "invalid usage after commit", frames: [][]byte{start, invalidUsage}},
		{name: "redaction failure after commit", frames: [][]byte{start, redactionFail}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin, sink := localProviderWithSink(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				_, _ = w.Write(bytes.Join(tc.frames, nil))
			})
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
			tr.answer(t.Context(), pin, []byte("{}"))

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			first, err := awsframe.ReadEvent(w.Body, 4096)
			if err != nil {
				t.Fatalf("read first frame: %v", err)
			}
			if first.Headers.Get(":event-type") != eventstream.StringValue("chunk") {
				t.Fatalf("unexpected first frame headers: %+v", first.Headers)
			}
			exc, err := awsframe.ReadEvent(w.Body, 4096)
			if err != nil {
				t.Fatalf("read trailing exception frame: %v", err)
			}
			if exc.Headers.Get(":message-type") != eventstream.StringValue("exception") ||
				exc.Headers.Get(":content-type") != eventstream.StringValue("application/json") ||
				exc.Headers.Get(":exception-type") != eventstream.StringValue("internalServerException") {
				t.Fatalf("unexpected exception headers: %+v", exc.Headers)
			}
			if w.Body.Len() != 0 {
				t.Fatalf("unexpected trailing bytes: %d", w.Body.Len())
			}
			if len(sink.envelopes) != 1 || !sink.envelopes[0].Committed || sink.envelopes[0].Status != http.StatusOK {
				t.Fatalf("unexpected settlement envelopes: %+v", sink.envelopes)
			}
			if len(sink.envelopes[0].Attempts) != 1 || !sink.envelopes[0].Attempts[0].Committed {
				t.Fatalf("attempt facts = %+v, want 1 committed attempt", sink.envelopes[0].Attempts)
			}
		})
	}
}

type failingStreamWriter struct {
	*httptest.ResponseRecorder
	failWrite bool
	failFlush bool
	writes    int
}

func (w *failingStreamWriter) SetReadDeadline(time.Time) error  { return nil }
func (w *failingStreamWriter) SetWriteDeadline(time.Time) error { return nil }
func (w *failingStreamWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.failWrite {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}
func (w *failingStreamWriter) FlushError() error {
	if w.failFlush {
		return io.ErrClosedPipe
	}
	w.ResponseRecorder.Flush()
	return nil
}

func TestInvokeStreamContentTypeAndCancellation(t *testing.T) {
	t.Parallel()
	start := chunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":4}}}`)
	stop := chunk(t, `{"type":"message_stop"}`)

	t.Run("preserves upstream Content-Type when present", func(t *testing.T) {
		t.Parallel()
		k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream; charset=binary")
			_, _ = w.Write(bytes.Join([][]byte{start, stop}, nil))
		})
		w := deadlineRecorder{httptest.NewRecorder()}
		x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
		tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
		tr.answer(t.Context(), pin, []byte("{}"))
		if got := w.Header().Get("Content-Type"); got != "application/vnd.amazon.eventstream; charset=binary" {
			t.Fatalf("Content-Type = %q, want upstream value", got)
		}
	})

	t.Run("defaults Content-Type when upstream omits it", func(t *testing.T) {
		t.Parallel()
		k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = nil
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Join([][]byte{start, stop}, nil))
		})
		w := deadlineRecorder{httptest.NewRecorder()}
		x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
		tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
		tr.answer(t.Context(), pin, []byte("{}"))
		if got := w.Header().Get("Content-Type"); got != "application/vnd.amazon.eventstream" {
			t.Fatalf("Content-Type = %q, want application/vnd.amazon.eventstream", got)
		}
	})

	for _, tc := range []struct {
		name      string
		failWrite bool
		failFlush bool
		wantState usage.ClientState
	}{
		{name: "client write failure settles cancelled without exception frame", failWrite: true, wantState: usage.ClientUnobserved},
		{name: "client flush failure settles cancelled without exception frame", failFlush: true, wantState: usage.ClientPartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin, sink := localProviderWithSink(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				_, _ = w.Write(bytes.Join([][]byte{start, stop}, nil))
			})
			w := &failingStreamWriter{ResponseRecorder: httptest.NewRecorder(), failWrite: tc.failWrite, failFlush: tc.failFlush}
			x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
			s := surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}
			endpoint, err := pin.Provider.Connector().ResourceURL(pin.Model, "/model/"+pin.Model+"/invoke-with-response-stream", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, failure := k.Retained.PinnedDo(t.Context(), x, pin, http.MethodPost, endpoint, []byte("{}"), "application/json")
			if failure != nil {
				t.Fatalf("PinnedDo failed: %+v", failure)
			}
			defer func() { _ = resp.Body.Close() }()
			resp.Exchange.Fact().Interaction = &usage.InteractionEvidence{ClientState: usage.ClientUnobserved}
			s.relayStream(t.Context(), w, x, resp, pin.Provider.Connector().Model(pin.Model))

			fact := x.Accounting.LastAttemptFact()
			if fact == nil || !fact.Committed || fact.Class != kernel.ClassCancelled {
				t.Fatalf("attempt fact = %+v, want committed ClassCancelled", fact)
			}
			if fact.Interaction == nil || fact.Interaction.ClientState != tc.wantState {
				t.Fatalf("client state = %+v, want %q", fact.Interaction, tc.wantState)
			}
			if w.writes != 1 {
				t.Fatalf("writes = %d, want 1 (no exception frame write after cancellation)", w.writes)
			}
			if len(sink.envelopes) != 1 || sink.envelopes[0].Outcome != "cancelled" || sink.envelopes[0].Status != 0 {
				t.Fatalf("unexpected settlement envelopes: %+v", sink.envelopes)
			}
		})
	}
}

func TestInvokeResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    int
		headers   http.Header
		body      string
		wantCode  string
		wantMsg   string
		forbidSub string
	}{
		{
			name:   "OK",
			status: 200,
			body:   `{"usage":{"inputTokens":2,"outputTokens":5},"value":"ok"}`,
		},
		{
			name:      "body __type fallback",
			status:    400,
			body:      `{"__type":"ns#Invalid","message":"invalid provider-secret"}`,
			wantCode:  "Invalid",
			wantMsg:   "invalid [REDACTED]",
			forbidSub: "ns#",
		},
		{
			name:      "X-Amzn-Errortype coral suffix without __type",
			status:    400,
			headers:   http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
			body:      `{"message":"Malformed input for provider-secret"}`,
			wantCode:  "ValidationException",
			wantMsg:   "Malformed input for [REDACTED]",
			forbidSub: "internal.amazon.com",
		},
		{
			name:      "X-Amzn-Errortype namespace prefix with capitalized Message",
			status:    429,
			headers:   http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}},
			body:      `{"Message":"Rate exceeded for provider-secret"}`,
			wantCode:  "ThrottlingException",
			wantMsg:   "Rate exceeded for [REDACTED]",
			forbidSub: "com.amazonaws.bedrock#",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != `{"input":"hello"}` || r.Header.Get("Accept") != "application/json" {
					t.Errorf("request %s %v", data, err)
				}
				w.Header().Set("Content-Type", "application/json")
				for name, values := range tc.headers {
					for _, value := range values {
						w.Header().Add(name, value)
					}
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke", nil), wire.BedrockInvoke, "unary")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "unary", upstream: "invoke"}
			tr.answer(t.Context(), pin, []byte(`{"input":"hello"}`))
			if w.Code != tc.status || strings.Contains(w.Body.String(), "provider-secret") {
				t.Fatalf("response %d %s", w.Code, w.Body)
			}
			if tc.status == 200 {
				fact := x.Accounting.LastAttemptFact()
				if w.Body.String() != tc.body || fact == nil || fact.Usage == nil || fact.Usage.TotalTokens != 7 {
					t.Fatalf("result %s attempt %+v", w.Body, fact)
				}
				return
			}
			if !strings.Contains(w.Body.String(), tc.wantCode) || !strings.Contains(w.Body.String(), tc.wantMsg) || strings.Contains(w.Body.String(), tc.forbidSub) {
				t.Fatalf("error %s (want code %q, msg %q, forbid %q)", w.Body, tc.wantCode, tc.wantMsg, tc.forbidSub)
			}
			if gotHeader := w.Header().Get("X-Amzn-Errortype"); gotHeader != tc.wantCode {
				t.Fatalf("X-Amzn-Errortype = %q, want %q", gotHeader, tc.wantCode)
			}
		})
	}
}

func TestInvokeUsageAndImageValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body           string
		in, out, total int64
	}{
		{`{"usage":{"prompt_tokens":0,"completion_tokens":5,"totalTokens":8}}`, 0, 5, 8},
		{`{"usage":{"input_tokens":2,"output_tokens":5,"totalTokens":-1}}`, 2, 5, 7},
		{`{"prompt_token_count":2,"generation_token_count":3}`, 2, 3, 5},
		{`{"inputTextTokenCount":4}`, 4, 0, 4},
	} {
		u := observeGenericInvokeUsage([]byte(tc.body))
		if u == nil || u.InputTokens != tc.in || u.OutputTokens != tc.out || u.TotalTokens != tc.total {
			t.Fatalf("%s usage %+v", tc.body, u)
		}
	}
	for _, raw := range []string{`{}`, `{"usage":{"inputTokens":2}}`, `{"usage":{"inputTokens":-1,"outputTokens":4}}`, `{"inputTextTokenCount":-2}`} {
		if u := observeGenericInvokeUsage([]byte(raw)); u != nil {
			t.Fatalf("%s invented usage %+v", raw, u)
		}
	}
	for _, raw := range []string{`{}`, `{"images":["ok",""]}`, `{"images":["ok"],"error":"failed"}`} {
		if e := validateInvoke(nil, "amazon.titan-image-generator-fixture", []byte(raw)); e == nil || e.Status != 502 {
			t.Fatalf("image %s failure %v", raw, e)
		}
	}
	if err := validateTitanImage([]byte(`{"images":["one","two"]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestInvokeStreamErrorFrame(t *testing.T) {
	t.Parallel()
	var errFrame bytes.Buffer
	msg := eventstream.Message{}
	msg.Headers.Set(":message-type", eventstream.StringValue("error"))
	msg.Headers.Set(":error-code", eventstream.StringValue("InternalFailure"))
	msg.Headers.Set(":error-message", eventstream.StringValue("rejected provider-secret"))
	if err := eventstream.NewEncoder().Encode(&errFrame, msg); err != nil {
		t.Fatal(err)
	}
	stop := chunk(t, `{"type":"message_stop"}`)

	k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(bytes.Join([][]byte{errFrame.Bytes(), stop}, nil))
	})
	w := deadlineRecorder{httptest.NewRecorder()}
	x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
	tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
	tr.answer(t.Context(), pin, []byte("{}"))

	fact := x.Accounting.LastAttemptFact()
	if w.Code != 200 || !w.Flushed || fact == nil || fact.Class != kernel.ClassUpstreamServer || fact.UsageComplete {
		t.Fatalf("status %d attempt %+v body %q", w.Code, fact, w.Body)
	}
	got, err := awsframe.ReadEvent(w.Body, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Payload) != 0 {
		t.Fatalf("expected empty payload, got %q", got.Payload)
	}
	if got.Headers.Get(":message-type") != eventstream.StringValue("error") ||
		got.Headers.Get(":error-code") != eventstream.StringValue("InternalFailure") ||
		got.Headers.Get(":error-message") != eventstream.StringValue("rejected [REDACTED]") {
		t.Fatalf("unexpected forwarded headers: %+v", got.Headers)
	}
	if w.Body.Len() != 0 {
		t.Fatalf("unexpected trailing bytes: %d", w.Body.Len())
	}
}

func TestBedrockChunkFailureRedaction(t *testing.T) {
	t.Parallel()
	x := &kernel.Run{}
	x.Accounting.SensitiveRef().Add("provider-secret")
	msg := eventstream.Message{Payload: kernel.MustJSON(map[string]any{
		"bytes":   []byte(`{"type":"error","error":{"message":"failed provider-secret"}}`),
		"trace":   "using provider-secret",
		"request": "keep",
	})}
	msg.Headers.Set(":message-type", eventstream.StringValue("event"))
	msg.Headers.Set(":event-type", eventstream.StringValue("chunk"))
	msg.Headers.Set("diagnostic", eventstream.BytesValue("trace provider-secret"))
	observed, err := protocols.ObserveBedrockEvent(&msg, 4096)
	if err != nil || !observed.Failed {
		t.Fatalf("failed chunk observation %+v err %v", observed, err)
	}
	if err := redactBedrockFailure(x, &msg, observed); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Bytes          []byte
		Trace, Request string
	}
	if err := json.Unmarshal(msg.Payload, &envelope); err != nil {
		t.Fatal(err)
	}
	if string(envelope.Bytes) != `{"type":"error","error":{"message":"failed [REDACTED]"}}` || envelope.Trace != "using [REDACTED]" || envelope.Request != "keep" {
		t.Errorf("unexpected chunk %s, trace %q, request %q", envelope.Bytes, envelope.Trace, envelope.Request)
	}
	if header, ok := msg.Headers.Get("diagnostic").(eventstream.BytesValue); !ok || string(header) != "trace [REDACTED]" {
		t.Errorf("unexpected binary header %q", header)
	}
}

func TestBedrockExceptionRedaction(t *testing.T) {
	t.Parallel()
	x := &kernel.Run{}
	x.Accounting.SensitiveRef().Add("provider-secret")
	for _, name := range []string{"trace", "trace-provider-secret"} {
		msg := eventstream.Message{Payload: []byte(`{"message":"failed provider-secret","request":"keep"}`)}
		msg.Headers.Set(":message-type", eventstream.StringValue("exception"))
		msg.Headers.Set(name, eventstream.StringValue("trace provider-secret"))
		observed, err := protocols.ObserveBedrockEvent(&msg, 4096)
		if err != nil || !observed.Failed {
			t.Fatalf("exception %v", err)
		}
		err = redactBedrockFailure(x, &msg, observed)
		if name != "trace" {
			if err == nil {
				t.Fatal("allowed credential in header name")
			}
			continue
		}
		var payload struct{ Message, Request string }
		if err != nil || json.Unmarshal(msg.Payload, &payload) != nil || payload.Request != "keep" || payload.Message != "failed [REDACTED]" || msg.Headers.Get(name) != eventstream.StringValue("trace [REDACTED]") {
			t.Fatalf("exception %s %v error %v", msg.Payload, msg.Headers, err)
		}
	}

	emptyErr := eventstream.Message{}
	emptyErr.Headers.Set(":message-type", eventstream.StringValue("error"))
	emptyErr.Headers.Set(":error-code", eventstream.StringValue("code provider-secret"))
	emptyErr.Headers.Set(":error-message", eventstream.StringValue("failed provider-secret"))
	observed, err := protocols.ObserveBedrockEvent(&emptyErr, 4096)
	if err != nil || !observed.Failed || observed.Source.Valid() {
		t.Fatalf("empty error observation %+v err %v", observed, err)
	}
	if err := redactBedrockFailure(x, &emptyErr, observed); err != nil {
		t.Fatalf("redactBedrockFailure failed on empty error payload: %v", err)
	}
	if len(emptyErr.Payload) != 0 ||
		emptyErr.Headers.Get(":error-code") != eventstream.StringValue("code [REDACTED]") ||
		emptyErr.Headers.Get(":error-message") != eventstream.StringValue("failed [REDACTED]") {
		t.Fatalf("empty error redaction payload=%q headers=%+v", emptyErr.Payload, emptyErr.Headers)
	}
}

func (testRuntime) Authenticate(key string) (*authority.Authority, error) {
	return &authority.Authority{ID: key, Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}, nil
}

func TestInvokeAdmission(t *testing.T) {
	t.Parallel()
	k, _ := localProvider(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") })
	mux := http.NewServeMux()
	Register(Dependencies{Entry: k.Entry, Settle: k.Settle, Infer: k.Inference.InferenceHandler}, mux, &resources.Store{})
	for _, tc := range []struct {
		path, key string
		status    int
	}{
		{"local/invoke", "", 401},
		{"bedrock/claude-3-5-sonnet/invoke", "", 401},
		{"bedrock%2Fclaude-3-5-sonnet/invoke", "", 401},
		{"team/bedrock/claude-3-5-sonnet/invoke-with-response-stream", "caller", 404},
		{"bad%20slug/invoke", "caller", 400},
		{"bedrock%2F..%2Fsecret/invoke", "caller", 400},
		{"bedrock/claude-3-5-sonnet/unknown", "caller", 404},
		{"missing/invoke-with-response-stream", "caller", 404},
	} {
		r := httptest.NewRequest("POST", "/bedrock/model/"+tc.path, nil)
		r.Header.Set("X-OLP-API-Key", tc.key)
		w := deadlineRecorder{httptest.NewRecorder()}
		mux.ServeHTTP(w, r)
		if w.Code != tc.status || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s returned %d %s", tc.path, w.Code, w.Body)
		}
	}
}

// dispatchedDeadline simulates a deadline that expires only after the test
// provider receives the POST. A short wall clock timer can instead expire
// during credential setup or dialing on a loaded builder.
type dispatchedDeadline struct{ context.Context }

func (d dispatchedDeadline) Err() error {
	if d.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestInvokeUpstreamErrorMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		status         int
		headers        http.Header
		body           string
		preTimeout     bool
		postTimeout    bool
		wantStatus     int
		wantRetryAfter string
		wantErrorType  string
		wantCode       string
		forbidSub      string
	}{
		{
			name:           "429 preserves Retry-After and ThrottlingException",
			status:         http.StatusTooManyRequests,
			headers:        http.Header{"X-Amzn-Errortype": {"ThrottlingException"}, "Retry-After": {"7"}},
			body:           `{"message":"Rate limit exceeded"}`,
			wantStatus:     http.StatusTooManyRequests,
			wantRetryAfter: "7",
			wantErrorType:  "ThrottlingException",
			wantCode:       "ThrottlingException",
		},
		{
			name:          "403 credential error remaps to 502 upstream_permission_denied",
			status:        http.StatusForbidden,
			headers:       http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			body:          `{"message":"AWS credential expired for provider-secret"}`,
			wantStatus:    http.StatusBadGateway,
			wantErrorType: "InternalServerException",
			wantCode:      "upstream_permission_denied",
			forbidSub:     "AWS credential expired",
		},
		{
			name:          "pre-dispatch timeout maps to 504 gateway_timeout and ModelTimeoutException",
			preTimeout:    true,
			wantStatus:    http.StatusGatewayTimeout,
			wantErrorType: "ModelTimeoutException",
			wantCode:      "gateway_timeout",
		},
		{
			name:          "post-dispatch timeout on at-most-once POST maps to 502 ambiguous_upstream_result",
			postTimeout:   true,
			wantStatus:    http.StatusBadGateway,
			wantErrorType: "InternalServerException",
			wantCode:      "ambiguous_upstream_result",
		},
		{
			name:          "400 ValidationException preserved",
			status:        http.StatusBadRequest,
			headers:       http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/"}},
			body:          `{"message":"Malformed payload"}`,
			wantStatus:    http.StatusBadRequest,
			wantErrorType: "ValidationException",
			wantCode:      "ValidationException",
		},
		{
			name:          "424 ModelErrorException forwarded",
			status:        http.StatusFailedDependency,
			headers:       http.Header{"X-Amzn-Errortype": {"ModelErrorException:http://internal.amazon.com/coral/"}},
			body:          `{"message":"Model failed with provider-secret"}`,
			wantStatus:    http.StatusFailedDependency,
			wantErrorType: "ModelErrorException",
			wantCode:      "ModelErrorException",
			forbidSub:     "provider-secret",
		},
		{
			name:          "408 ModelTimeoutException forwarded",
			status:        http.StatusRequestTimeout,
			headers:       http.Header{"X-Amzn-Errortype": {"ModelTimeoutException:"}},
			body:          `{"message":"Model timed out"}`,
			wantStatus:    http.StatusRequestTimeout,
			wantErrorType: "ModelTimeoutException",
			wantCode:      "ModelTimeoutException",
		},
		{
			name:          "402 ServiceQuotaExceededException forwarded",
			status:        http.StatusPaymentRequired,
			headers:       http.Header{"X-Amzn-Errortype": {"ServiceQuotaExceededException:"}},
			body:          `{"message":"Quota exceeded"}`,
			wantStatus:    http.StatusPaymentRequired,
			wantErrorType: "ServiceQuotaExceededException",
			wantCode:      "ServiceQuotaExceededException",
		},
		{
			name:           "429 ModelNotReadyException preserves code and Retry-After",
			status:         http.StatusTooManyRequests,
			headers:        http.Header{"X-Amzn-Errortype": {"ModelNotReadyException:"}, "Retry-After": {"6"}},
			body:           `{"message":"Model is not ready"}`,
			wantStatus:     http.StatusTooManyRequests,
			wantRetryAfter: "6",
			wantErrorType:  "ModelNotReadyException",
			wantCode:       "ModelNotReadyException",
		},
		{
			name:          "500 ModelErrorException maps to 502 while preserving exception type",
			status:        http.StatusInternalServerError,
			headers:       http.Header{"X-Amzn-Errortype": {"ModelErrorException:"}},
			body:          `{"message":"Model internal error"}`,
			wantStatus:    http.StatusBadGateway,
			wantErrorType: "ModelErrorException",
			wantCode:      "ModelErrorException",
		},
		{
			name:          "401 credential failure isolated as 502 InternalServerException",
			status:        http.StatusUnauthorized,
			headers:       http.Header{"X-Amzn-Errortype": {"UnrecognizedClientException:"}},
			body:          `{"message":"Invalid security token for provider-secret"}`,
			wantStatus:    http.StatusBadGateway,
			wantErrorType: "InternalServerException",
			wantCode:      "upstream_authentication_failed",
			forbidSub:     "Invalid security token",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deadline, expire := context.WithCancel(t.Context())
			defer expire()
			block := make(chan struct{})
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.postTimeout {
					expire()
					select {
					case <-block:
					case <-r.Context().Done():
					}
					return
				}
				for name, vals := range tc.headers {
					for _, v := range vals {
						w.Header().Add(name, v)
					}
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			t.Cleanup(func() { close(block) })
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest(http.MethodPost, "/bedrock/model/local/invoke", nil), wire.BedrockInvoke, "unary")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "unary", upstream: "invoke"}
			ctx := t.Context()
			switch {
			case tc.preTimeout:
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			case tc.postTimeout:
				ctx = dispatchedDeadline{deadline}
			}
			tr.answer(ctx, pin, []byte(`{"input":"hello"}`))
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", w.Code, tc.wantStatus, w.Body.String())
			}
			if got := w.Header().Get("Retry-After"); got != tc.wantRetryAfter {
				t.Fatalf("Retry-After = %q, want %q", got, tc.wantRetryAfter)
			}
			if got := w.Header().Get("X-Amzn-Errortype"); got != tc.wantErrorType {
				t.Fatalf("X-Amzn-Errortype = %q, want %q", got, tc.wantErrorType)
			}
			if !strings.Contains(w.Body.String(), `"`+tc.wantCode+`"`) {
				t.Fatalf("body = %s, want code %q", w.Body.String(), tc.wantCode)
			}
			if tc.forbidSub != "" && strings.Contains(w.Body.String(), tc.forbidSub) {
				t.Fatalf("body leaked %q: %s", tc.forbidSub, w.Body.String())
			}
		})
	}
}

func TestInvokeStreamNonClaudeModels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		model        string
		frames       [][]byte
		wantComplete bool
		wantIn       int64
		wantOut      int64
		wantTotal    int64
		wantHasUsage bool
	}{
		{
			name:  "Amazon Nova with invocationMetrics",
			model: "amazon.nova-pro-v1:0",
			frames: [][]byte{
				chunk(t, `{"contentBlockDelta":{"delta":{"text":"Hello"},"contentBlockIndex":0}}`),
				chunk(t, `{"messageStop":{"stopReason":"end_turn"}}`),
				chunk(t, `{"metadata":{"usage":{"inputTokens":10,"outputTokens":5}},"amazon-bedrock-invocationMetrics":{"inputTokenCount":10,"outputTokenCount":5}}`),
			},
			wantComplete: true,
			wantHasUsage: true,
			wantIn:       10,
			wantOut:      5,
			wantTotal:    15,
		},
		{
			name:  "Amazon Nova without invocationMetrics",
			model: "amazon.nova-pro-v1:0",
			frames: [][]byte{
				chunk(t, `{"contentBlockDelta":{"delta":{"text":"Hello"},"contentBlockIndex":0}}`),
				chunk(t, `{"metadata":{"usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15}}}`),
			},
			wantComplete: false,
			wantHasUsage: true,
			wantIn:       10,
			wantOut:      5,
			wantTotal:    15,
		},
		{
			name:  "Meta Llama with invocationMetrics",
			model: "meta.llama3-70b-instruct-v1:0",
			frames: [][]byte{
				chunk(t, `{"generation":"Hello","prompt_token_count":null,"generation_token_count":1,"stop_reason":null}`),
				chunk(t, `{"generation":"","prompt_token_count":12,"generation_token_count":8,"stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":12,"outputTokenCount":8}}`),
			},
			wantComplete: true,
			wantHasUsage: true,
			wantIn:       12,
			wantOut:      8,
			wantTotal:    20,
		},
		{
			name:  "Meta Llama without invocationMetrics",
			model: "meta.llama3-70b-instruct-v1:0",
			frames: [][]byte{
				chunk(t, `{"generation":"Hello","prompt_token_count":null,"generation_token_count":1,"stop_reason":null}`),
				chunk(t, `{"generation":"","prompt_token_count":12,"generation_token_count":8,"stop_reason":"stop"}`),
			},
			wantComplete: false,
			wantHasUsage: true,
			wantIn:       12,
			wantOut:      8,
			wantTotal:    20,
		},
		{
			name:  "Amazon Titan with invocationMetrics",
			model: "amazon.titan-text-express-v1",
			frames: [][]byte{
				chunk(t, `{"outputText":"Hello","index":0,"inputTextTokenCount":9,"outputTextTokenCount":3}`),
				chunk(t, `{"outputText":"","index":0,"completionReason":"FINISH","amazon-bedrock-invocationMetrics":{"inputTokenCount":9,"outputTokenCount":4}}`),
			},
			wantComplete: true,
			wantHasUsage: true,
			wantIn:       9,
			wantOut:      4,
			wantTotal:    13,
		},
		{
			name:  "Amazon Titan without invocationMetrics",
			model: "amazon.titan-text-express-v1",
			frames: [][]byte{
				chunk(t, `{"outputText":"Hello","index":0,"inputTextTokenCount":9,"outputTextTokenCount":4,"completionReason":"FINISH"}`),
			},
			wantComplete: false,
			wantHasUsage: true,
			wantIn:       9,
			wantOut:      4,
			wantTotal:    13,
		},
		{
			name:  "Mistral with invocationMetrics",
			model: "mistral.mistral-large-2402-v1:0",
			frames: [][]byte{
				chunk(t, `{"outputs":[{"text":"Hello","stop_reason":null}]}`),
				chunk(t, `{"outputs":[{"text":"","stop_reason":"stop"}],"amazon-bedrock-invocationMetrics":{"inputTokenCount":7,"outputTokenCount":6}}`),
			},
			wantComplete: true,
			wantHasUsage: true,
			wantIn:       7,
			wantOut:      6,
			wantTotal:    13,
		},
		{
			name:  "Mistral without invocationMetrics",
			model: "mistral.mistral-large-2402-v1:0",
			frames: [][]byte{
				chunk(t, `{"outputs":[{"text":"Hello","stop_reason":null}]}`),
				chunk(t, `{"outputs":[{"text":"","stop_reason":"stop"}]}`),
			},
			wantComplete: false,
			wantHasUsage: false,
		},
		{
			name:  "Cohere with invocationMetrics",
			model: "cohere.command-r-plus-v1:0",
			frames: [][]byte{
				chunk(t, `{"type":"text-generation","text":"Hello"}`),
				chunk(t, `{"type":"stream-end","finish_reason":"COMPLETE","amazon-bedrock-invocationMetrics":{"inputTokenCount":14,"outputTokenCount":9}}`),
			},
			wantComplete: true,
			wantHasUsage: true,
			wantIn:       14,
			wantOut:      9,
			wantTotal:    23,
		},
		{
			name:  "Cohere without invocationMetrics",
			model: "cohere.command-r-plus-v1:0",
			frames: [][]byte{
				chunk(t, `{"type":"text-generation","text":"Hello"}`),
				chunk(t, `{"type":"stream-end","finish_reason":"COMPLETE"}`),
			},
			wantComplete: false,
			wantHasUsage: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin, sink := localProviderWithSink(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				_, _ = w.Write(bytes.Join(tc.frames, nil))
			})
			pin.Model = tc.model
			pin.Target.ProviderModel = tc.model
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
			tr.answer(t.Context(), pin, []byte("{}"))

			fact := x.Accounting.LastAttemptFact()
			if w.Code != http.StatusOK || !w.Flushed || fact == nil || !fact.Committed || fact.Class != kernel.ClassSuccess || fact.UsageComplete != tc.wantComplete {
				t.Fatalf("status=%d flushed=%v fact=%+v wantClass=%q wantComplete=%v", w.Code, w.Flushed, fact, kernel.ClassSuccess, tc.wantComplete)
			}
			if tc.wantHasUsage {
				if fact.Usage == nil || fact.Usage.InputTokens != tc.wantIn || fact.Usage.OutputTokens != tc.wantOut || fact.Usage.TotalTokens != tc.wantTotal {
					t.Fatalf("usage = %+v, want in=%d out=%d total=%d", fact.Usage, tc.wantIn, tc.wantOut, tc.wantTotal)
				}
			} else if fact.Usage != nil {
				t.Fatalf("usage = %+v, want nil", fact.Usage)
			}
			if len(sink.envelopes) != 1 || !sink.envelopes[0].Committed || sink.envelopes[0].Status != http.StatusOK {
				t.Fatalf("envelopes = %+v, want 1 committed 200 envelope", sink.envelopes)
			}
			for _, frame := range tc.frames {
				msg, err := awsframe.ReadEvent(w.Body, 4096)
				want, decodeErr := awsframe.ReadEvent(bytes.NewReader(frame), 4096)
				if err != nil || decodeErr != nil || !bytes.Equal(msg.Payload, want.Payload) || msg.Headers.Get(":event-type") != eventstream.StringValue("chunk") {
					t.Fatalf("frame mismatch got=%s err=%v decodeErr=%v", msg.Payload, err, decodeErr)
				}
			}
			if w.Body.Len() != 0 {
				t.Fatalf("unexpected trailing bytes (synthetic exception?): %d", w.Body.Len())
			}
		})
	}
}

func TestInvokeStreamClaudeAndEdgeContracts(t *testing.T) {
	t.Parallel()

	t.Run("Claude model without message_stop fails with ClassProtocol and trailing exception", func(t *testing.T) {
		t.Parallel()
		contentDelta := chunk(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`)
		metricsOnly := chunk(t, `{"type":"content_block_stop","index":0,"amazon-bedrock-invocationMetrics":{"inputTokenCount":4,"outputTokenCount":3}}`)
		k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			_, _ = w.Write(bytes.Join([][]byte{contentDelta, metricsOnly}, nil))
		})
		pin.Model = "anthropic.claude-3-5-sonnet-20241022-v2:0"
		pin.Target.ProviderModel = pin.Model
		w := deadlineRecorder{httptest.NewRecorder()}
		x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
		tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
		tr.answer(t.Context(), pin, []byte("{}"))

		fact := x.Accounting.LastAttemptFact()
		if w.Code != http.StatusOK || fact == nil || fact.Class != kernel.ClassProtocol || fact.UsageComplete {
			t.Fatalf("status=%d fact=%+v, want 200 ClassProtocol incomplete", w.Code, fact)
		}
		for range 2 {
			if _, err := awsframe.ReadEvent(w.Body, 4096); err != nil {
				t.Fatalf("read chunk: %v", err)
			}
		}
		exc, err := awsframe.ReadEvent(w.Body, 4096)
		if err != nil {
			t.Fatalf("expected trailing exception frame: %v", err)
		}
		if exc.Headers.Get(":message-type") != eventstream.StringValue("exception") ||
			exc.Headers.Get(":exception-type") != eventstream.StringValue("internalServerException") {
			t.Fatalf("unexpected exception headers: %+v", exc.Headers)
		}
	})

	t.Run("non-Claude empty stream returns 502 InternalServerException", func(t *testing.T) {
		t.Parallel()
		k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		})
		pin.Model = "meta.llama3-70b-instruct-v1:0"
		pin.Target.ProviderModel = pin.Model
		w := deadlineRecorder{httptest.NewRecorder()}
		x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
		tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
		tr.answer(t.Context(), pin, []byte("{}"))

		if w.Code != http.StatusBadGateway || w.Header().Get("X-Amzn-Errortype") != "InternalServerException" {
			t.Fatalf("status=%d errortype=%q body=%q, want 502 InternalServerException", w.Code, w.Header().Get("X-Amzn-Errortype"), w.Body.String())
		}
	})

	t.Run("non-Claude mid-frame truncation fails with ClassProtocol and trailing exception", func(t *testing.T) {
		t.Parallel()
		first := chunk(t, `{"contentBlockDelta":{"delta":{"text":"Hi"},"contentBlockIndex":0}}`)
		second := chunk(t, `{"contentBlockDelta":{"delta":{"text":"!"},"contentBlockIndex":0}}`)
		k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			_, _ = w.Write(bytes.Join([][]byte{first, second[:8]}, nil))
		})
		pin.Model = "amazon.nova-pro-v1:0"
		pin.Target.ProviderModel = pin.Model
		w := deadlineRecorder{httptest.NewRecorder()}
		x := k.Entry.SessionCall(w, httptest.NewRequest("POST", "/bedrock/model/local/invoke-with-response-stream", nil), wire.BedrockInvoke, "streaming")
		tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Egress: k.Services.Egress}}, w: w, x: x, mode: "streaming", upstream: "invoke-with-response-stream"}
		tr.answer(t.Context(), pin, []byte("{}"))

		fact := x.Accounting.LastAttemptFact()
		if w.Code != http.StatusOK || fact == nil || fact.Class != kernel.ClassProtocol || fact.UsageComplete {
			t.Fatalf("status=%d fact=%+v, want 200 ClassProtocol incomplete", w.Code, fact)
		}
		if _, err := awsframe.ReadEvent(w.Body, 4096); err != nil {
			t.Fatalf("read first chunk: %v", err)
		}
		exc, err := awsframe.ReadEvent(w.Body, 4096)
		if err != nil {
			t.Fatalf("expected trailing exception frame: %v", err)
		}
		if exc.Headers.Get(":message-type") != eventstream.StringValue("exception") ||
			exc.Headers.Get(":exception-type") != eventstream.StringValue("internalServerException") {
			t.Fatalf("unexpected exception headers: %+v", exc.Headers)
		}
	})
}
