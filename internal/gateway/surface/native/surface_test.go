package native

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	relay "github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type offlineRuntime struct{ kernel.Runtime }

func (offlineRuntime) Release() *release.Release { return nil }

func TestNativeRoutes(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Runtime: offlineRuntime{}, Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" }, Egress: &egress.Policy{}}, kernel.Config{MaxInFlight: 1})
	mux := http.NewServeMux()
	Register(resourcehttp.SurfaceDependencies{Entry: k.Entry, Settle: k.Settle, Infer: func(f wire.Format, opts kernel.InferenceOptions) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(string(f) + "/" + opts.Dialect + "/" + r.PathValue("model")))
		}
	}}, mux)
	for _, tc := range []struct {
		dialect  string
		model    string
		want     string
		family   wire.Format
		fallback string
	}{
		{wire.Dialect(wire.MistralFIM), "local", "local", wire.MistralFIM, ""},
		{wire.Dialect(wire.CohereChat), "cohere/command-r", "cohere/command-r", wire.CohereChat, ""},
		{wire.Dialect(wire.CohereChat), "cohere%2Fcommand-r", "cohere/command-r", wire.CohereChat, ""},
		{"custom", "team/vendor/model-v1", "team/vendor/model-v1", "", "custom"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/native/"+tc.dialect+"/models/"+tc.model, nil))
		if w.Body.String() != string(tc.family)+"/"+tc.fallback+"/"+tc.want {
			t.Fatalf("dialect %s model %s routed to %s", tc.dialect, tc.model, w.Body)
		}
	}
	for _, bad := range []string{
		"/native/custom/models/team%2F..%2Fsecret",
		"/native/custom/models/team%2F%2Fmodel",
		"/native/custom/models/team/model/",
		"/native/custom/models/",
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", bad, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("POST %s status = %d, want 404 (body %s)", bad, w.Code, w.Body)
		}
	}
	for _, tc := range []struct {
		dialect, route, origin, code string
		status                       int
	}{
		{"unknown", "local", "", "not_found", 404},
		{duplex.BedrockRealtime, "local", "https://foreign.test", "origin_forbidden", 403},
		{duplex.BedrockRealtime, "bedrock/nova-sonic", "", "websocket_upgrade_required", 400},
		{duplex.BedrockRealtime, "team/bedrock/nova-sonic", "", "websocket_upgrade_required", 400},
		{duplex.BedrockRealtime, "bedrock%2Fnova-sonic", "", "websocket_upgrade_required", 400},
		{duplex.BedrockRealtime, "bedrock%2F..%2Fsecret", "", "not_found", 404},
		{duplex.BedrockRealtime, "bedrock/nova-sonic/", "", "not_found", 404},
	} {
		r := httptest.NewRequest("GET", "/native/"+tc.dialect+"/sessions/"+tc.route, nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("route %s handshake %d %s", tc.route, w.Code, w.Body)
		}
	}
	preflight := httptest.NewRecorder()
	mux.ServeHTTP(preflight, httptest.NewRequest("OPTIONS", "/native/custom/models/team/model", nil))
	if preflight.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d, want 204", preflight.Code)
	}
}

func newRelay(t *testing.T) *duplexRelay {
	t.Helper()
	template, err := duplex.Compile(duplex.Config{Model: "fixture", Provider: connectors.Config{
		Kind: connectors.KindBedrock, VendorID: "amazon-bedrock", ProfileID: duplex.BedrockRealtime,
		ProfileRevision: connectors.ProfileRevision, AuthMode: connectors.AuthStatic, CloudRegion: "us-east-1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	x := &kernel.Run{}
	x.Accounting.SensitiveRef().Add("provider-secret")
	return &duplexRelay{x: x, observer: template.Observer(4096), transport: template.Transport(), maxBytes: 4096}
}

func TestDuplexFramesAndProviderFailure(t *testing.T) {
	t.Parallel()
	st := newRelay(t)
	input := []byte(`{"event":{"textInput":{"content":"hello"}}}`)
	got, err := st.onClientFrame(websocket.MessageBinary, input)
	if err != nil || !bytes.Equal(got, input) {
		t.Fatalf("client frame %s %v", got, err)
	}
	if _, err := st.onClientFrame(websocket.MessageText, []byte(`{"event":{"completionStart":{}}}`)); !errors.Is(err, relay.ErrClientProtocol) {
		t.Fatalf("client frame error %v", err)
	}
	if _, err := st.onProviderFrame(websocket.MessageText, input); !errors.Is(err, relay.ErrProtocol) {
		t.Fatalf("provider frame error %v", err)
	}
	action, err := st.onProviderFrame(websocket.MessageText, []byte(`{"event":{"error":{"message":"invalid provider-secret"}}}`))
	if err != nil || !errors.Is(action.StopErr, relay.ErrProviderError) || bytes.Contains(action.Payload, []byte("provider-secret")) || !bytes.Contains(action.Payload, []byte("invalid")) {
		t.Fatalf("provider failure %+v %v", action, err)
	}
	if code, _ := st.resolveClose(relay.Result{FirstErr: action.StopErr}); code != websocket.StatusInternalError {
		t.Fatalf("close code %v", code)
	}
}

func TestDuplexCloseDuringAndAfterTurn(t *testing.T) {
	t.Parallel()
	st := newRelay(t)
	send := func(raw string) {
		t.Helper()
		action, err := st.onProviderFrame(websocket.MessageText, []byte(raw))
		if err != nil || action.StopErr != nil || string(action.Payload) != raw {
			t.Fatalf("relay %s %v", action.Payload, err)
		}
	}
	send(`{"event":{"completionStart":{}}}`)
	normal := websocket.CloseError{Code: websocket.StatusNormalClosure}
	code, err := st.resolveClose(relay.Result{FirstErr: normal})
	if code != websocket.StatusInternalError || !errors.Is(err, relay.ErrIncomplete) {
		t.Fatalf("early close %v %v", code, err)
	}
	if _, complete, err := st.finalize(relay.Result{ClientFailed: true, FirstErr: normal, CloseCode: normal.Code}); complete || !errors.Is(err, relay.ErrClientClosed) {
		t.Fatalf("client close %t %v", complete, err)
	}
	send(`{"event":{"usageEvent":{"totalInputTokens":3,"totalOutputTokens":5,"totalTokens":8}}}`)
	send(`{"event":{"completionEnd":{}}}`)
	code, err = st.resolveClose(relay.Result{FirstErr: normal})
	usage, complete, err := st.finalize(relay.Result{FirstErr: err, CloseCode: code})
	if err != nil || !complete || usage == nil || usage.InputTokens != 3 || usage.OutputTokens != 5 || usage.TotalTokens != 8 {
		t.Fatalf("final usage %+v complete %t err %v", usage, complete, err)
	}
	for _, reserved := range []websocket.StatusCode{
		websocket.StatusNoStatusRcvd,
		websocket.StatusAbnormalClosure,
		websocket.StatusTLSHandshake,
	} {
		if got, _ := st.resolveClose(relay.Result{FirstErr: websocket.CloseError{Code: reserved}}); got != websocket.StatusInternalError {
			t.Fatalf("resolveClose(%d) = %d, want %d", reserved, got, websocket.StatusInternalError)
		}
	}
}

type fakeNativeUpstreamPeer struct {
	reads chan error
}

func (p *fakeNativeUpstreamPeer) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case err := <-p.reads:
		return 0, nil, err
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (*fakeNativeUpstreamPeer) Write(context.Context, websocket.MessageType, []byte) error {
	return nil
}
func (*fakeNativeUpstreamPeer) Ping(context.Context) error               { return nil }
func (*fakeNativeUpstreamPeer) Close(websocket.StatusCode, string) error { return nil }
func (*fakeNativeUpstreamPeer) CloseNow() error                          { return nil }

func TestNativeDuplexForwardsUpstreamCloseCodeAndRedactedReason(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		upstreamErr error
		wantCode    websocket.StatusCode
		wantReason  string
	}{
		{
			name:        "protocol error 1002",
			upstreamErr: websocket.CloseError{Code: websocket.StatusProtocolError, Reason: "bad frame provider-secret"},
			wantCode:    websocket.StatusProtocolError,
			wantReason:  "bad frame [REDACTED]",
		},
		{
			name:        "policy violation 1008",
			upstreamErr: websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "denied provider-secret"},
			wantCode:    websocket.StatusPolicyViolation,
			wantReason:  "denied [REDACTED]",
		},
		{
			name:        "internal error 1011",
			upstreamErr: websocket.CloseError{Code: websocket.StatusInternalError, Reason: "upstream crash"},
			wantCode:    websocket.StatusInternalError,
			wantReason:  "upstream crash",
		},
		{
			name:        "private error 4000",
			upstreamErr: websocket.CloseError{Code: 4000, Reason: "rate limited provider-secret"},
			wantCode:    4000,
			wantReason:  "rate limited [REDACTED]",
		},
		{
			name:        "reserved 1005 normalized to 1011",
			upstreamErr: websocket.CloseError{Code: websocket.StatusNoStatusRcvd},
			wantCode:    websocket.StatusInternalError,
			wantReason:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			st := newRelay(t)
			upstream := &fakeNativeUpstreamPeer{reads: make(chan error, 1)}
			done := make(chan error, 1)
			s := surface{kernel: resourcehttp.SurfaceDependencies{Log: slog.New(slog.DiscardHandler)}}

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept client: %v", err)
					return
				}
				defer func() { _ = client.CloseNow() }()
				_, _, relayErr := s.relayNativeDuplex(ctx, st.x, nil, client, upstream, "tok", st.observer, st.transport, st.maxBytes)
				done <- relayErr
			}))
			defer server.Close()

			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.CloseNow() }()

			upstream.reads <- tc.upstreamErr
			_, _, err = client.Read(ctx)
			var ce websocket.CloseError
			if !errors.As(err, &ce) {
				t.Fatalf("client read err = %v, want CloseError", err)
			}
			if ce.Code != tc.wantCode {
				t.Fatalf("client close code = %d, want %d", ce.Code, tc.wantCode)
			}
			if ce.Reason != tc.wantReason {
				t.Fatalf("client close reason = %q, want %q", ce.Reason, tc.wantReason)
			}
			if strings.Contains(ce.Reason, "provider-secret") {
				t.Fatalf("client close reason leaked secret: %q", ce.Reason)
			}

			select {
			case relayErr := <-done:
				if relayErr == nil {
					t.Fatalf("expected non-nil relay error")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestDuplexSetupBindsModelAndBodyLimit(t *testing.T) {
	t.Parallel()
	const setup = `{"setup":{"model":"models/local"}}`
	for _, tc := range []struct {
		name, frame, route, model string
		max                       int64
		code                      websocket.StatusCode
	}{
		{"exact limit", setup, "local", "local", int64(len(setup)), 0},
		{"wildcard", `{"setup":{"model":"models/team/local"}}`, "team/*", "team/local", 128, 0},
		{"qualified model", `{"setup":{"model":"projects/p/locations/us/publishers/google/models/team/local"}}`, "team/*", "team/local", 128, 0},
		{"nested models", `{"setup":{"model":"models/team/models/local"}}`, "team/*", "team/models/local", 128, 0},
		{"wrong wildcard model", `{"setup":{"model":"models/team/other"}}`, "team/*", "team/local", 128, websocket.StatusPolicyViolation},
		{"wrong model", `{"setup":{"model":"models/other"}}`, "local", "local", 128, websocket.StatusPolicyViolation},
		{"resumption", `{"setup":{"model":"local","sessionResumption":{"handle":"foreign"}}}`, "local", "local", 128, websocket.StatusPolicyViolation},
		{"oversize", setup, "local", "local", int64(len(setup) - 1), websocket.StatusMessageTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile, ok := duplex.Lookup(duplex.VertexRealtime)
			if !ok {
				t.Fatal("missing duplex profile")
			}
			k := kernel.New(kernel.Options{Getenv: func(string) string { return "" }, Egress: &egress.Policy{}, Log: slog.New(slog.DiscardHandler)}, kernel.Config{MaxEventBytes: 1024})
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.SetPathValue("route", tc.model)
			tr := turn{surface: surface{kernel: resourcehttp.SurfaceDependencies{Entry: k.Entry}}, descriptor: profile, r: req}
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = conn.CloseNow() }()
				frame, _, failure := tr.readSetup(r.Context(), conn, &routing.Route{Slug: tc.route, Behavior: routing.Behavior{MaxBodyBytes: &tc.max}})
				if failure != nil {
					if tc.code == 0 || failure.Code != tc.code || len(frame) != 0 {
						t.Errorf("refused setup %q with %+v", frame, failure)
					}
					return
				}
				if tc.code != 0 || string(frame) != tc.frame {
					t.Errorf("unexpected accepted setup %q", frame)
				}
			}))
			defer server.Close()
			conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.CloseNow() }()
			if err := conn.Write(t.Context(), websocket.MessageText, []byte(tc.frame)); err != nil {
				t.Fatal(err)
			}
			<-done
		})
	}
}

func (offlineRuntime) RoutingInputs() *signals.Inputs { return nil }
func (offlineRuntime) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ID: token, Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}, nil
}

func TestDuplexCredentials(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Runtime: offlineRuntime{}, Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" }, Egress: &egress.Policy{}}, kernel.Config{})
	s := surface{kernel: resourcehttp.SurfaceDependencies{Entry: k.Entry}}
	for _, tc := range []struct {
		headers   http.Header
		key, code string
	}{
		{nil, "", "invalid_api_key"},
		{http.Header{"Authorization": {"Bearer first", "Bearer second"}}, "", "invalid_api_key"},
		{http.Header{"Authorization": {"Bearer first"}, "X-Api-Key": {"second"}}, "first", ""},
		{http.Header{"X-Api-Key": {" second "}, "X-Goog-Api-Key": {"third"}}, "second", ""},
		{http.Header{"X-Goog-Api-Key": {" third "}}, "third", ""},
		{http.Header{"X-Api-Key": {"key"}, "X-Olp-Attribution": {"[]"}}, "", "invalid_attribution"},
	} {
		r := httptest.NewRequest("GET", "/native/custom/sessions/route", nil)
		r.Header = tc.headers
		x := k.Entry.SessionCall(httptest.NewRecorder(), r, wire.NativeDuplex, "realtime")
		caller, key, e := s.admitDuplexCaller(x, r)
		if tc.code != "" {
			if e == nil || e.Code != tc.code || key != "" {
				t.Fatalf("headers %v key %q error %v", tc.headers, key, e)
			}
			continue
		}
		if e != nil || key != tc.key || caller.ID != tc.key {
			t.Fatalf("headers %v caller %q key %q error %v", tc.headers, caller.ID, key, e)
		}
	}
}

type setupPeer struct {
	kernel.DuplexPeer
	reply    string
	received *bytes.Buffer
}

func (p setupPeer) Read(context.Context) (websocket.MessageType, []byte, error) {
	return websocket.MessageBinary, []byte(p.reply), nil
}
func (p setupPeer) Write(_ context.Context, kind websocket.MessageType, body []byte) error {
	if kind != websocket.MessageBinary {
		return errors.New("changed frame type")
	}
	_, err := p.received.Write(body)
	return err
}

func TestSetupAcknowledgement(t *testing.T) {
	t.Parallel()
	template, err := duplex.Compile(duplex.Config{Model: "fixture", Provider: connectors.Config{
		Kind: connectors.KindVertexAI, VendorID: "google-vertex", ProfileID: duplex.VertexRealtime, ProfileRevision: connectors.ProfileRevision,
		AuthMode: connectors.AuthServiceAccount, Endpoint: "https://us-central1-aiplatform.googleapis.com", CloudProject: "project", CloudRegion: "us-central1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	const ack = `{"setupComplete":{}}`
	for _, reply := range []string{`{"serverContent":{"turnComplete":true}}`, "{", ack} {
		var received bytes.Buffer
		err := awaitSetupAck(t.Context(), setupPeer{reply: reply}, setupPeer{received: &received}, template.Observer(4096), time.Second)
		if reply == ack {
			if err != nil || received.String() != reply {
				t.Fatalf("ack %q error %v", received.String(), err)
			}
		} else if !errors.Is(err, relay.ErrProtocol) || received.Len() != 0 {
			t.Fatalf("invalid ack %s forwarded %q error %v", reply, received.String(), err)
		}
	}
}
