package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/tests/harness/golden"
	"github.com/tyk-swe/olp/tests/harness/money"
)

const sessionGolden = "testdata/sessions.golden.json"

type sessionStep struct {
	read  bool
	write string
}

type sessionSurface struct {
	name      string
	path      string
	client    string
	final     string
	strict    bool
	budgeted  bool
	configure func(*routing.Provider, string)
	mock      string
	upstream  []sessionStep
}

func sessionSurfaces() []sessionSurface {
	done := `{"type":"response.done","response":{"id":"r1","usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}}`
	return []sessionSurface{
		{
			name: "openai realtime", path: "/v1/realtime?model=" + routeSlug, final: "response.done", mock: "a", budgeted: true,
			configure: func(p *routing.Provider, _ string) {
				p.Kind, p.ProfileID, p.ProfileRevision = "azure_openai", "azure-v1-chat", connectors.ProfileRevision
				p.Capabilities = []routing.Capability{{Model: modelA, Operation: "realtime", Surface: "openai", Mode: "realtime"}}
			},
			upstream: []sessionStep{{write: done}},
		},
		{
			name: "gemini live", path: "/ws/" + connectors.GeminiLiveMethod, final: "usageMetadata", mock: "ws",
			client: `{"setup":{"model":"models/` + routeSlug + `"}}`,
			configure: func(p *routing.Provider, upstream string) {
				p.Kind, p.ProfileID, p.ProfileRevision = "gemini", "gemini-live", connectors.ProfileRevision
				p.Endpoint = upstream + "/v1beta"
				p.Capabilities = []routing.Capability{{Model: modelA, Operation: "realtime", Surface: "gemini", Mode: "realtime"}}
			},
			upstream: []sessionStep{
				{read: true}, {write: `{"setupComplete":{}}`},
				{write: `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":11,"responseTokenCount":7,"totalTokenCount":18}}`},
			},
		},
		{
			name: "native duplex", path: "/native/xai-realtime/sessions/" + routeSlug, final: "response.done", mock: "a", strict: true,
			client: `{"type":"session.update","session":{"type":"realtime","voice":"eve"}}`,
			configure: func(p *routing.Provider, _ string) {
				p.ProfileID, p.ProfileRevision, p.VendorID = "xai-realtime", connectors.ProfileRevision, "xai"
				p.Capabilities = []routing.Capability{{Model: modelA, Operation: "realtime", Surface: "native", Mode: "realtime"}}
			},
			upstream: []sessionStep{{write: `{"type":"session.created","session":{"id":"sess-upstream"}}`}, {read: true}, {write: done}},
		},
	}
}

type sessionCondition struct {
	name           string
	limited        bool
	upstreamCloses bool
}

type sessionRecord struct {
	Handshake int                `json:"handshake"`
	Refusal   any                `json:"refusal,omitempty"`
	Received  []any              `json:"received"`
	Close     int                `json:"refusal_close,omitempty"`
	Reason    string             `json:"refusal_reason,omitempty"`
	Upstream  []any              `json:"upstream"`
	Dials     int                `json:"dials"`
	Envelopes []recordedEnvelope `json:"envelopes"`
	Holds     []money.Hold       `json:"holds,omitempty"`
}

func (s sessionSurface) publish(t *testing.T, h *surfaceHarness) {
	t.Helper()
	shape := func(snapshot *routing.Snapshot) {
		for id, provider := range snapshot.Providers {
			if provider.Name != "a" {
				continue
			}
			s.configure(&provider, h.upstream.URL)
			snapshot.Providers[id] = provider
		}
		route := snapshot.Routes[routeSlug]
		route.Operations, route.Targets = []string{"realtime"}, route.Targets[:1]
		snapshot.Routes[routeSlug] = route
	}
	if s.strict {
		strictRelease(t, h.harness, shape)
		return
	}
	h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) { shape(snapshot) })
}

func runSessionCase(t *testing.T, surface sessionSurface, condition sessionCondition) sessionRecord {
	t.Helper()
	h := newSurfaceHarness(t, condition.limited)
	surface.publish(t, h)
	h.price(t, surface.budgeted && !condition.limited)
	var mu sync.Mutex
	upstream := []any{}
	h.mock.set(surface.mock, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
		for _, step := range surface.upstream {
			if !step.read {
				if conn.Write(r.Context(), websocket.MessageText, []byte(step.write)) != nil {
					return
				}
				continue
			}
			_, frame, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			mu.Lock()
			upstream = append(upstream, h.stable(frame))
			mu.Unlock()
		}
		for !condition.upstreamCloses {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	record := sessionRecord{Received: []any{}}
	var refusal error
	var lastFrame time.Time
	conn, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + fullKey}}})
	if response != nil {
		record.Handshake = response.StatusCode
	}
	if err != nil {
		if response != nil {
			raw, _ := io.ReadAll(response.Body)
			record.Refusal = h.stable(raw)
		}
	} else {
		defer func() { _ = conn.CloseNow() }()
		if surface.client != "" {
			if err := conn.Write(ctx, websocket.MessageText, []byte(surface.client)); err != nil {
				t.Fatal(err)
			}
		}
		for {
			_, frame, err := conn.Read(ctx)
			if err != nil {
				refusal = err
				break
			}
			record.Received = append(record.Received, h.stable(frame))
			if !condition.upstreamCloses && strings.Contains(string(frame), surface.final) {
				lastFrame = h.gateway.Entry.Now()
				_ = conn.Close(websocket.StatusNormalClosure, "")
				break
			}
		}
	}
	select {
	case <-h.returned:
	case <-ctx.Done():
		t.Fatal("session handler did not return")
	}
	mu.Lock()
	defer mu.Unlock()
	record.Upstream, record.Dials, record.Envelopes, record.Holds = upstream, h.mock.count(surface.mock), h.envelopes(), h.ledger.Drain()
	if !lastFrame.IsZero() {
		attempt := h.sink.last(t).Attempts[0]
		if attempt.StartedAt.Add(attempt.Duration).Before(lastFrame) {
			t.Fatalf("attempt duration %s stopped before the last relay frame", attempt.Duration)
		}
	}
	if record.Dials == 0 && refusal != nil {
		record.Close, record.Reason = int(websocket.CloseStatus(refusal)), closeReason(refusal)
	}
	return record
}

func closeReason(err error) string {
	if closed, ok := errors.AsType[websocket.CloseError](err); ok {
		return closed.Reason
	}
	return ""
}

func TestSessionsGolden(t *testing.T) {
	conditions := []sessionCondition{{name: "client closes"}, {name: "upstream closes", upstreamCloses: true}, {name: "limits unavailable", limited: true}}
	cases := []golden.Case{}
	for _, surface := range sessionSurfaces() {
		for _, condition := range conditions {
			cases = append(cases, golden.Case{Name: surface.name + ", " + condition.name, Run: func(t *testing.T) any { return runSessionCase(t, surface, condition) }})
		}
	}
	golden.Check(t, sessionGolden, cases)
}

func TestVertexNativeVideoUsage(t *testing.T) {
	t.Parallel()
	config := connectors.Config{
		Kind: "vertex_ai", VendorID: "google-vertex", ProfileID: "vertex-realtime", ProfileRevision: connectors.ProfileRevision,
		Endpoint:    "https://us-central1-aiplatform.googleapis.com/v1/projects/audit-project/locations/us-central1/publishers/google",
		CloudRegion: "us-central1", CloudProject: "audit-project", AuthMode: "service_account",
	}
	template, err := duplex.Compile(duplex.Config{Provider: config, Model: "audit-model"})
	if err != nil {
		t.Fatal(err)
	}
	rate := func(s string) *string { return &s }
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{TokenRates: rates.TokenRates{InputPerMillion: rate("1"), CachedInputPerMillion: rate("0.5"), ImageInputPerMillion: rate("5"), CachedImageInputPerMillion: rate("2"), OutputPerMillion: rate("1")}}})
	reference := usage.AttemptUsage{
		Evidence: usage.EvidenceObservedComplete,
		UsageQuantities: usage.UsageQuantities{
			InputTokens: new(int64(10)), OutputTokens: new(int64(2)), CachedInputTokens: new(int64(3)),
			ImageInputTokens: new(int64(7)), CachedImageInputTokens: new(int64(3)),
		},
	}
	expectedCost, priced := price.Cost(reference, time.Time{}, true, nil)
	if !priced {
		t.Fatal("reference usage is unpriced")
	}
	for _, test := range []struct{ name, prompt, cached string }{
		{"image", `{"modality":"IMAGE","tokenCount":7}`, `{"modality":"IMAGE","tokenCount":3}`},
		{"video", `{"modality":"VIDEO","tokenCount":7}`, `{"modality":"VIDEO","tokenCount":3}`},
		{"mixed", `{"modality":"IMAGE","tokenCount":2},{"modality":"VIDEO","tokenCount":5}`, `{"modality":"IMAGE","tokenCount":1},{"modality":"VIDEO","tokenCount":2}`},
	} {
		o := template.Observer(1 << 20)
		frame := fmt.Sprintf(`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"responseTokenCount":2,"totalTokenCount":12,"cachedContentTokenCount":3,"promptTokensDetails":[{"modality":"TEXT","tokenCount":3},%s],"cacheTokensDetails":[%s]}}`, test.prompt, test.cached)
		if _, err := o.ServerFrame([]byte(frame)); err != nil {
			t.Fatal(err)
		}
		if !o.Complete() {
			t.Fatalf("%s usage is incomplete", test.name)
		}
		got := o.Usage()
		if got.ImageInputTokens == nil || *got.ImageInputTokens != 7 || got.CachedImageInputTokens == nil || *got.CachedImageInputTokens != 3 {
			t.Errorf("%s visual usage = image %v, cached image %v, want 7 and 3", test.name, got.ImageInputTokens, got.CachedImageInputTokens)
		}
		cost, ok := price.Cost(usage.ObservedAttemptUsage(got, o.Complete(), "realtime"), time.Time{}, true, nil)
		if !ok {
			t.Fatalf("%s usage is unpriced", test.name)
		}
		if cost.String() != expectedCost.String() {
			t.Errorf("%s cost = %s, want image-equivalent cost %s", test.name, cost.String(), expectedCost.String())
		}
	}
	observer := template.Observer(1 << 20)
	audio := `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":12,"responseTokenCount":5,"totalTokenCount":17,"cachedContentTokenCount":5,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":2},{"modality":"AUDIO","tokenCount":7}],"cacheTokensDetails":[{"modality":"AUDIO","tokenCount":1},{"modality":"AUDIO","tokenCount":4}],"responseTokensDetails":[{"modality":"AUDIO","tokenCount":3},{"modality":"AUDIO","tokenCount":2}]}}`
	if _, err := observer.ServerFrame([]byte(audio)); err != nil {
		t.Fatal(err)
	}
	got := observer.Usage()
	for _, check := range []struct {
		name string
		got  *int64
		want int64
	}{
		{"input", got.AudioInputTokens, 9},
		{"cached", got.CachedAudioInputTokens, 5},
		{"output", got.AudioOutputTokens, 5},
	} {
		if check.got == nil || *check.got != check.want {
			t.Errorf("%s audio usage = %v, want %d", check.name, check.got, check.want)
		}
	}
}

func settledSessionUsage(t *testing.T, record sessionRecord) *wire.Usage {
	t.Helper()
	if len(record.Envelopes) != 1 || len(record.Envelopes[0].Attempts) != 1 {
		t.Fatalf("envelopes = %+v, want one envelope with one attempt", record.Envelopes)
	}
	settled, ok := record.Envelopes[0].Attempts[0].Usage.(*wire.Usage)
	if !ok || settled == nil {
		t.Fatalf("settled usage = %#v, want observed usage", record.Envelopes[0].Attempts[0].Usage)
	}
	return settled
}

func assertUsageShare(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %d", name, got, want)
	}
}

func TestGeminiLiveModalitySharesSettle(t *testing.T) {
	surface := sessionSurfaces()[1]
	surface.upstream = []sessionStep{
		{read: true}, {write: `{"setupComplete":{}}`},
		{write: `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":16,"responseTokenCount":5,"totalTokenCount":21,"cachedContentTokenCount":6,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":7},{"modality":"IMAGE","tokenCount":3}],"cacheTokensDetails":[{"modality":"AUDIO","tokenCount":2},{"modality":"IMAGE","tokenCount":4}],"responseTokensDetails":[{"modality":"AUDIO","tokenCount":1}]}}`},
	}
	settled := settledSessionUsage(t, runSessionCase(t, surface, sessionCondition{name: "modality shares"}))
	assertUsageShare(t, "audio input", settled.AudioInputTokens, 7)
	assertUsageShare(t, "image input", settled.ImageInputTokens, 3)
	assertUsageShare(t, "cached audio input", settled.CachedAudioInputTokens, 2)
	assertUsageShare(t, "cached image input", settled.CachedImageInputTokens, 4)
	assertUsageShare(t, "audio output", settled.AudioOutputTokens, 1)

}

func TestGeminiLiveUsageAccumulatesAcrossTurns(t *testing.T) {
	t.Parallel()
	surface := sessionSurfaces()[1]
	surface.final = `{"serverContent":{"turnComplete":true}}`
	surface.upstream = []sessionStep{
		{read: true}, {write: `{"setupComplete":{}}`},
		// groundingMetadata is a serverContent field, https://ai.google.dev/api/live, accessed 2026-11-28.
		{write: `{"serverContent":{"turnComplete":true,"groundingMetadata":{"webSearchQueries":["a","b"]}},"usageMetadata":{"promptTokenCount":10,"responseTokenCount":5,"toolUsePromptTokenCount":3,"thoughtsTokenCount":2,"cachedContentTokenCount":4,"totalTokenCount":12,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":6}],"cacheTokensDetails":[{"modality":"IMAGE","tokenCount":2}],"responseTokensDetails":[{"modality":"AUDIO","tokenCount":1}]}}`},
		{write: `{"serverContent":{"groundingMetadata":{"webSearchQueries":["c"]}}}`},
		{write: `{"usageMetadata":{"promptTokenCount":7,"responseTokenCount":3,"thoughtsTokenCount":1,"cachedContentTokenCount":2,"totalTokenCount":99,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":2}],"cacheTokensDetails":[{"modality":"IMAGE","tokenCount":1}]}}`},
		{write: `{"serverContent":{"turnComplete":true}}`},
	}
	settled := settledSessionUsage(t, runSessionCase(t, surface, sessionCondition{name: "two turns"}))
	const want = `{"input_tokens":20,"output_tokens":11,"total_tokens":119,"cached_input_tokens":6,"audio_input_tokens":8,"audio_output_tokens":1,"cached_image_input_tokens":3,"tool_calls":{"google_search_prompt":1,"google_search_query":3},"reasoning_tokens":3}`
	if got, err := json.Marshal(settled); err != nil || string(got) != want {
		t.Fatalf("usage = %s, want %s: %v", got, want, err)
	}
}

func TestHoldSessionExposureSweepsExpired(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)
	s := &Sessions{flow: &workflow.Engine{Now: func() time.Time { return now }}}
	s.HoldSessionExposure("live", now.Add(time.Hour))
	s.HoldSessionExposure("live", now.Add(time.Minute))
	s.HoldSessionExposure("expired", now.Add(-time.Hour))
	s.HoldSessionExposure("other", now.Add(10*time.Minute))
	now = now.Add(5 * time.Minute)
	check := func(key string, want bool) {
		t.Helper()
		if got, err := s.SessionExposureHeld(t.Context(), key); err != nil || got != want {
			t.Fatalf("held(%q) = %v, err %v, want %v", key, got, err, want)
		}
	}
	check("live", true)
	check("other", true)
	check("expired", false)
	now = now.Add(10 * time.Minute)
	check("other", false)
	check("live", true)
}

func TestNativeDuplexUsageAccounting(t *testing.T) {
	t.Parallel()
	vertex := connectors.Config{
		Kind: "vertex_ai", VendorID: "google-vertex", ProfileID: "vertex-realtime", ProfileRevision: connectors.ProfileRevision,
		Endpoint:    "https://us-central1-aiplatform.googleapis.com/v1/projects/audit-project/locations/us-central1/publishers/google",
		CloudRegion: "us-central1", CloudProject: "audit-project", AuthMode: "service_account",
	}
	bedrock := connectors.Config{
		Kind: "bedrock", VendorID: "amazon-bedrock", ProfileID: "bedrock-realtime", ProfileRevision: connectors.ProfileRevision,
		Endpoint:    transport.Endpoints().DefaultProfileEndpoint("bedrock", "bedrock-realtime", "us-east-1", ""),
		CloudRegion: "us-east-1", AuthMode: connectors.AuthStatic,
	}
	xai := connectors.Config{
		Kind: "openai_compatible", VendorID: "xai", ProfileID: "xai-realtime", ProfileRevision: connectors.ProfileRevision,
		Endpoint: "https://api.x.ai/v1", AuthMode: "api_key",
	}
	const manualTurns = `{"type":"session.update","session":{"turn_detection":null}}`
	for _, tc := range []struct {
		name           string
		provider       connectors.Config
		client, server []string
		want           string
		complete       bool
	}{
		{"Vertex sums turns and reads trailing usage", vertex, nil, []string{
			// grounding_metadata is server content, https://docs.cloud.google.com/vertex-ai/generative-ai/docs/model-reference/multimodal-live, accessed 2026-11-28.
			`{"serverContent":{"groundingMetadata":{"webSearchQueries":["a","b"]}}}`,
			`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"responseTokenCount":5,"toolUsePromptTokenCount":3,"thoughtsTokenCount":2,"cachedContentTokenCount":4,"totalTokenCount":12,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":6}],"responseTokensDetails":[{"modality":"AUDIO","tokenCount":1}]}}`,
			`{"serverContent":{"turnComplete":true,"groundingMetadata":{"webSearchQueries":["c"]}}}`,
			`{"usageMetadata":{"promptTokenCount":7,"responseTokenCount":3,"totalTokenCount":99,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":2}]}}`,
		}, `{"input_tokens":20,"output_tokens":10,"total_tokens":119,"cached_input_tokens":4,"audio_input_tokens":8,"audio_output_tokens":1,"tool_calls":{"google_search_prompt":1,"google_search_query":3},"reasoning_tokens":2}`, true},
		{"Vertex turn without usage", vertex, nil, []string{`{"serverContent":{"turnComplete":true}}`}, `null`, false},
		{"Nova Sonic keeps the largest running total", bedrock, nil, []string{
			`{"event":{"completionStart":{}}}`,
			`{"event":{"usageEvent":{"totalInputTokens":10,"totalOutputTokens":5,"totalTokens":15,"details":{"total":{"input":{"speechTokens":6},"output":{"speechTokens":4}}}}}}`,
			`{"event":{"usageEvent":{"totalInputTokens":25,"totalOutputTokens":12,"totalTokens":37,"details":{"total":{"input":{"speechTokens":14},"output":{"speechTokens":9}}}}}}`,
			`{"event":{"usageEvent":{"totalInputTokens":1,"totalOutputTokens":1,"totalTokens":2}}}`,
			`{"event":{"completionEnd":{}}}`,
		}, `{"input_tokens":25,"output_tokens":12,"total_tokens":37,"audio_input_tokens":14,"audio_output_tokens":9}`, true},
		{"Nova Sonic usage without a total", bedrock, nil, []string{`{"event":{"usageEvent":{"totalInputTokens":10,"totalOutputTokens":5}}}`}, `null`, false},
		{"Nova Sonic completion without usage", bedrock, nil, []string{
			`{"event":{"usageEvent":{"totalInputTokens":10,"totalOutputTokens":5,"totalTokens":15}}}`,
			`{"event":{"completionStart":{}}}`,
			`{"event":{"completionEnd":{}}}`,
		}, `{"input_tokens":10,"output_tokens":5,"total_tokens":15}`, false},
		{"xAI sums responses", xai, []string{manualTurns}, []string{
			`{"type":"response.created","response":{"id":"r1"}}`,
			`{"type":"response.done","response":{"id":"r1","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":21,"billable_audio_seconds":1.5}}}`,
			`{"type":"response.created","response":{"id":"r2"}}`,
			`{"type":"response.done","response":{"id":"r2","usage":{"input_tokens":4,"output_tokens":2}}}`,
		}, `{"input_tokens":14,"output_tokens":7,"total_tokens":27,"media_units":"1.5"}`, true},
		{"xAI bills seconds without tokens", xai, []string{manualTurns}, []string{
			`{"type":"response.done","response":{"id":"r1","usage":{"billable_audio_seconds":2.5}}}`,
		}, `{"input_tokens":0,"output_tokens":0,"total_tokens":0,"media_units":"2.5"}`, true},
		{"xAI duration billed session stays incomplete", xai, nil, []string{
			`{"type":"response.done","response":{"id":"r1","usage":{"input_tokens":10,"output_tokens":5}}}`,
		}, `{"input_tokens":10,"output_tokens":5,"total_tokens":15}`, false},
		{"xAI response without usage", xai, []string{manualTurns}, []string{`{"type":"response.done","response":{"id":"r1"}}`}, `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			template, err := duplex.Compile(duplex.Config{Provider: tc.provider, Model: "audit-model"})
			if err != nil {
				t.Fatal(err)
			}
			o := template.Observer(1 << 20)
			for _, frame := range tc.client {
				if err := o.ClientFrame([]byte(frame)); err != nil {
					t.Fatal(err)
				}
			}
			for _, frame := range tc.server {
				if _, err := o.ServerFrame([]byte(frame)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := json.Marshal(o.Usage())
			if err != nil || string(got) != tc.want || o.Complete() != tc.complete {
				t.Fatalf("usage = %s, complete = %t, want %s, %t: %v", got, o.Complete(), tc.want, tc.complete, err)
			}
		})
	}
}

func TestOpenAIRealtimeSubprotocolNegotiation(t *testing.T) {
	t.Parallel()

	for _, strict := range []bool{false, true} {
		mode := "non-strict"
		if strict {
			mode = "strict"
		}

		t.Run(mode+" negotiates and echoes subprotocol", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			var upstreamHeader string
			var mu sync.Mutex
			h.mock.set(surface.mock, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				upstreamHeader = r.Header.Get("Sec-WebSocket-Protocol")
				mu.Unlock()
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
					Subprotocols: []string{"realtime"},
				})
				if err != nil {
					return
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(surface.upstream[0].write))
				_, _, _ = conn.Read(r.Context())
			})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
				HTTPHeader:   http.Header{"Authorization": {"Bearer " + fullKey}},
				Subprotocols: []string{"openai-beta.realtime-v1", "realtime"},
			})
			if err != nil {
				t.Fatalf("websocket.Dial() error = %v", err)
			}
			defer func() { _ = conn.CloseNow() }()

			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
			}
			if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "realtime" {
				t.Fatalf("response Sec-WebSocket-Protocol = %q, want %q", got, "realtime")
			}
			if got := conn.Subprotocol(); got != "realtime" {
				t.Fatalf("conn.Subprotocol() = %q, want %q", got, "realtime")
			}

			_, frame, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("conn.Read() error = %v", err)
			}
			if !strings.Contains(string(frame), "response.done") {
				t.Fatalf("frame = %s, want response.done", frame)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
			select {
			case <-h.returned:
			case <-ctx.Done():
				t.Fatal("session handler did not return")
			}

			mu.Lock()
			gotUpstream := upstreamHeader
			mu.Unlock()
			if gotUpstream != "openai-beta.realtime-v1,realtime" {
				t.Fatalf("upstream Sec-WebSocket-Protocol = %q, want %q", gotUpstream, "openai-beta.realtime-v1,realtime")
			}
		})

		t.Run(mode+" connects without subprotocol", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			var upstreamHeader string
			var mu sync.Mutex
			h.mock.set(surface.mock, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				upstreamHeader = r.Header.Get("Sec-WebSocket-Protocol")
				mu.Unlock()
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(surface.upstream[0].write))
				_, _, _ = conn.Read(r.Context())
			})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer " + fullKey}},
			})
			if err != nil {
				t.Fatalf("websocket.Dial() error = %v", err)
			}
			defer func() { _ = conn.CloseNow() }()

			if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "" {
				t.Fatalf("response Sec-WebSocket-Protocol = %q, want empty", got)
			}
			_, _, err = conn.Read(ctx)
			if err != nil {
				t.Fatalf("conn.Read() error = %v", err)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
			select {
			case <-h.returned:
			case <-ctx.Done():
				t.Fatal("session handler did not return")
			}

			mu.Lock()
			gotUpstream := upstreamHeader
			mu.Unlock()
			if gotUpstream != "" {
				t.Fatalf("upstream Sec-WebSocket-Protocol = %q, want empty", gotUpstream)
			}
		})

		t.Run(mode+" rejects credential-bearing subprotocol before dialing upstream", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
				HTTPHeader:   http.Header{"Authorization": {"Bearer " + fullKey}},
				Subprotocols: []string{"realtime", "openai-insecure-api-key.sk-secret"},
			})
			if err == nil {
				t.Fatal("websocket.Dial() succeeded, want HTTP 400 error")
			}
			if resp == nil || resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("response status = %v, want %d", resp, http.StatusBadRequest)
			}
			select {
			case <-h.returned:
			case <-ctx.Done():
				t.Fatal("session handler did not return")
			}
			if dials := h.mock.count(surface.mock); dials != 0 {
				t.Fatalf("upstream dials = %d, want 0", dials)
			}
		})

		t.Run(mode+" upstream dial failure returns HTTP error before 101 and settles with error status", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			h.mock.set(surface.mock, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"unsupported_subprotocol","message":"unsupported subprotocol"}}`)
			})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
				HTTPHeader:   http.Header{"Authorization": {"Bearer " + fullKey}},
				Subprotocols: []string{"unsupported"},
			})
			if err == nil {
				t.Fatal("websocket.Dial() succeeded, want HTTP error before 101")
			}
			if resp == nil || resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode < 400 {
				t.Fatalf("response status = %v, want HTTP 4xx/5xx error before 101", resp)
			}
			select {
			case <-h.returned:
			case <-ctx.Done():
				t.Fatal("session handler did not return")
			}
			if dials := h.mock.count(surface.mock); dials != 1 {
				t.Fatalf("upstream dials = %d, want 1", dials)
			}
			envelopes := h.envelopes()
			if len(envelopes) != 1 {
				t.Fatalf("envelopes = %+v, want 1", envelopes)
			}
			if envelopes[0].Status != resp.StatusCode {
				t.Fatalf("settled status = %d, want %d (must not be 101)", envelopes[0].Status, resp.StatusCode)
			}
			if envelopes[0].Outcome != "failure" {
				t.Fatalf("settled outcome = %q, want failure", envelopes[0].Outcome)
			}
		})
	}

	t.Run("closes upstream connection if client upgrade fails", func(t *testing.T) {
		t.Parallel()
		surface := sessionSurfaces()[0]
		h := newSurfaceHarness(t, false)
		surface.publish(t, h)
		h.price(t, true)

		upstreamClosed := make(chan struct{}, 1)
		h.mock.set(surface.mock, func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"realtime"}})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, _, _ = conn.Read(r.Context())
			upstreamClosed <- struct{}{}
		})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://gateway.local"+surface.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+fullKey)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		req.Header.Set("Sec-WebSocket-Protocol", "realtime")

		// httptest.ResponseRecorder does not implement http.Hijacker, so
		// websocket.Accept fails after the upstream dial succeeds.
		rec := newNonHijackRecorder()
		h.server.Config.Handler.ServeHTTP(rec, req)

		select {
		case <-upstreamClosed:
		case <-time.After(3 * time.Second):
			t.Fatal("upstream connection was not closed after client upgrade failed")
		}
	})
}

// The handshake refuses a request without upgrade headers before it reads a
// credential, so only a real WebSocket dial reaches the route check.
func TestRealtimeHandshakeRefusesRouteOutsideKeyAllowlist(t *testing.T) {
	t.Parallel()
	surface := sessionSurfaces()[0]
	h := newSurfaceHarness(t, false)
	surface.publish(t, h)
	h.price(t, true)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + otherKey}},
	})
	if err == nil {
		_ = conn.CloseNow()
		t.Fatal("a key without the route opened a realtime session")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("response = %v (%v), want 403", resp, err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(body), "route_forbidden") {
		t.Fatalf("body = %s (%v), want route_forbidden", body, err)
	}
	select {
	case <-h.returned:
	case <-ctx.Done():
		t.Fatal("session handler did not return")
	}
	if dials := h.mock.count(surface.mock); dials != 0 {
		t.Fatalf("upstream dials = %d, want 0", dials)
	}
}

func TestOpenAIRealtimeHandshakeHeadersAndOpenAIBetaForwarding(t *testing.T) {
	t.Parallel()

	for _, strict := range []bool{false, true} {
		mode := "non-strict"
		if strict {
			mode = "strict"
		}

		t.Run(mode+" forwards multi-line OpenAI-Beta and drops browser/proxy headers", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			var upstreamHeaders http.Header
			var mu sync.Mutex
			h.mock.set(surface.mock, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				upstreamHeaders = r.Header.Clone()
				mu.Unlock()
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
					Subprotocols: []string{"realtime"},
				})
				if err != nil {
					return
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(surface.upstream[0].write))
				_, _, _ = conn.Read(r.Context())
			})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
				HTTPHeader: http.Header{
					"Authorization":   {"Bearer " + fullKey},
					"OpenAI-Beta":     {"realtime=v1", "assistants=v2"},
					"Cache-Control":   {"no-cache", "no-store"},
					"Pragma":          {"no-cache"},
					"Accept-Language": {"en-US,en;q=0.9", "fr-CA;q=0.8"},
					"X-Forwarded-For": {"192.0.2.43", "198.51.100.17"},
					"Forwarded":       {"for=192.0.2.43", "for=198.51.100.17"},
					"Via":             {"1.1 proxy-a", "1.1 proxy-b"},
				},
				Subprotocols: []string{"realtime", "openai-beta.realtime-v1"},
			})
			if err != nil {
				t.Fatalf("websocket.Dial() error = %v", err)
			}
			defer func() { _ = conn.CloseNow() }()

			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
			}
			_, frame, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("conn.Read() error = %v", err)
			}
			if !strings.Contains(string(frame), "response.done") {
				t.Fatalf("frame = %s, want response.done", frame)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
			select {
			case <-h.returned:
			case <-ctx.Done():
				t.Fatal("session handler did not return")
			}

			mu.Lock()
			got := upstreamHeaders
			mu.Unlock()
			if gotBeta := got.Values("OpenAI-Beta"); len(gotBeta) != 1 || gotBeta[0] != "realtime=v1,assistants=v2" {
				t.Fatalf("upstream OpenAI-Beta = %q, want [\"realtime=v1,assistants=v2\"]", gotBeta)
			}
			if got.Get("api-key") == "" && got.Get("Authorization") == "" {
				t.Fatalf("upstream provider credential header missing: %v", got)
			}
			if got.Get("Authorization") == "Bearer "+fullKey {
				t.Fatal("caller Authorization leaked to upstream")
			}
			for _, forbidden := range []string{"Cache-Control", "Pragma", "Accept-Language", "X-Forwarded-For", "Forwarded", "Via"} {
				if vals := got.Values(forbidden); len(vals) > 0 {
					t.Fatalf("upstream received non-forwarded header %s = %q", forbidden, vals)
				}
			}
		})

		for _, tc := range []struct {
			name   string
			values []string
		}{
			{"empty", []string{""}},
			{"whitespace", []string{"   "}},
			{"exceeds 2048 bytes", []string{strings.Repeat("a", 2049)}},
		} {
			t.Run(mode+" rejects malformed OpenAI-Beta ("+tc.name+") before dialing upstream", func(t *testing.T) {
				t.Parallel()
				surface := sessionSurfaces()[0]
				surface.strict = strict
				h := newSurfaceHarness(t, false)
				surface.publish(t, h)
				h.price(t, true)

				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
					HTTPHeader: http.Header{
						"Authorization": {"Bearer " + fullKey},
						"OpenAI-Beta":   tc.values,
					},
				})
				if err == nil {
					t.Fatal("websocket.Dial() succeeded, want HTTP 400 error")
				}
				if resp == nil || resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("response status = %v, want %d", resp, http.StatusBadRequest)
				}
				select {
				case <-h.returned:
				case <-ctx.Done():
					t.Fatal("session handler did not return")
				}
				if dials := h.mock.count(surface.mock); dials != 0 {
					t.Fatalf("upstream dials = %d, want 0", dials)
				}
			})
		}

		t.Run(mode+" rejects control character in OpenAI-Beta before dialing upstream", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://gateway.local"+surface.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Sec-WebSocket-Version", "13")
			req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			req.Header.Add("OpenAI-Beta", "realtime=v1\x7f")

			rec := newNonHijackRecorder()
			h.server.Config.Handler.ServeHTTP(rec, req)
			if rec.status != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.status, http.StatusBadRequest)
			}
			if dials := h.mock.count(surface.mock); dials != 0 {
				t.Fatalf("upstream dials = %d, want 0", dials)
			}
		})

		t.Run(mode+" negotiates multi-line Sec-WebSocket-Protocol", func(t *testing.T) {
			t.Parallel()
			surface := sessionSurfaces()[0]
			surface.strict = strict
			h := newSurfaceHarness(t, false)
			surface.publish(t, h)
			h.price(t, true)

			var upstreamProto string
			var mu sync.Mutex
			h.mock.set(surface.mock, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				upstreamProto = r.Header.Get("Sec-WebSocket-Protocol")
				mu.Unlock()
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
					Subprotocols: []string{"realtime"},
				})
				if err != nil {
					return
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(surface.upstream[0].write))
				_, _, _ = conn.Read(r.Context())
			})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			baseTransport := h.server.Client().Transport
			splitClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					cloned := req.Clone(req.Context())
					cloned.Header.Del("Sec-WebSocket-Protocol")
					cloned.Header.Add("Sec-WebSocket-Protocol", "openai-beta.realtime-v1")
					cloned.Header.Add("Sec-WebSocket-Protocol", "realtime")
					return baseTransport.RoundTrip(cloned)
				}),
			}
			conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.server.URL, "http")+surface.path, &websocket.DialOptions{
				HTTPClient:   splitClient,
				HTTPHeader:   http.Header{"Authorization": {"Bearer " + fullKey}},
				Subprotocols: []string{"openai-beta.realtime-v1", "realtime"},
			})
			if err != nil {
				t.Fatalf("websocket.Dial() error = %v", err)
			}
			defer func() { _ = conn.CloseNow() }()

			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
			}
			if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "realtime" {
				t.Fatalf("response Sec-WebSocket-Protocol = %q, want realtime", got)
			}
			_, frame, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("conn.Read() error = %v", err)
			}
			if !strings.Contains(string(frame), "response.done") {
				t.Fatalf("frame = %s, want response.done", frame)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
			select {
			case <-h.returned:
			case <-ctx.Done():
				t.Fatal("session handler did not return")
			}

			mu.Lock()
			gotProto := upstreamProto
			mu.Unlock()
			if gotProto != "openai-beta.realtime-v1,realtime" {
				t.Fatalf("upstream Sec-WebSocket-Protocol = %q, want openai-beta.realtime-v1,realtime", gotProto)
			}
		})
	}

	t.Run("prepareWebSocketDial does not overwrite slot credential headers", func(t *testing.T) {
		t.Parallel()
		surface := sessionSurfaces()[0]
		h := newSurfaceHarness(t, false)
		surface.publish(t, h)
		h.price(t, true)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://gateway.local"+surface.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		x := h.gateway.Entry.SessionCall(newNonHijackRecorder(), req, wire.Realtime, "realtime")
		snapshot := x.Snapshot()
		route, _, ok := snapshot.ResolveBoundRoute(routeSlug)
		if !ok {
			t.Fatal("route not found")
		}
		var provider routing.Provider
		var foundProvider bool
		for id, p := range snapshot.Providers() {
			if id == route.Targets[0].ProviderID {
				provider, foundProvider = p, true
				break
			}
		}
		if !foundProvider {
			t.Fatal("provider not found")
		}
		endpoint, err := provider.Connector().RealtimeURL(modelA)
		if err != nil {
			t.Fatal(err)
		}
		pin := &Pin{}
		pin.Provider, pin.Slot, pin.Model, pin.Target = provider, provider.Slots[0], modelA, route.Targets[0]

		prep, _, faultErr := h.gateway.Sessions.prepareWebSocketDial(t.Context(), x, pin, endpoint, http.Header{
			"api-key":       {"attacker-override"},
			"Authorization": {"Bearer attacker-override"},
			"OpenAI-Beta":   {"realtime=v1"},
		})
		if faultErr != nil {
			t.Fatalf("prepareWebSocketDial() error = %v", faultErr)
		}
		if got := prep.headers.Get("OpenAI-Beta"); got != "realtime=v1" {
			t.Fatalf("OpenAI-Beta = %q, want realtime=v1", got)
		}
		if got := prep.headers.Get("api-key"); got == "attacker-override" || got == "" {
			t.Fatalf("api-key = %q, want provider slot credential preserved", got)
		}
	})
}

type nonHijackRecorder struct {
	header http.Header
	status int
}

func newNonHijackRecorder() *nonHijackRecorder {
	return &nonHijackRecorder{header: make(http.Header)}
}

func (r *nonHijackRecorder) Header() http.Header         { return r.header }
func (r *nonHijackRecorder) WriteHeader(statusCode int)  { r.status = statusCode }
func (r *nonHijackRecorder) Write(p []byte) (int, error) { return len(p), nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
