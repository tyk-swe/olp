package kernel

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

func captureMetricValue(t *testing.T, m *capture.Manager, name, labelValue string) float64 {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(metric.Collector(m.Metrics))
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather capture metrics: %v", err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, sample := range family.GetMetric() {
			if labelValue == "" {
				return sample.GetCounter().GetValue()
			}
			for _, label := range sample.GetLabel() {
				if label.GetValue() == labelValue {
					return sample.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestPerRequestCaptureOptOutSignals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		body    string
		headers http.Header
	}{
		{
			name:    "X-OLP-Capture none",
			body:    `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}]}`,
			headers: http.Header{"X-Olp-Capture": {"none"}},
		},
		{
			name:    "X-OLP-Capture case-insensitive",
			body:    `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}]}`,
			headers: http.Header{"X-Olp-Capture": {" NONE "}},
		},
		{
			name:    "X-OLP-Capture repeated and listed",
			body:    `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}]}`,
			headers: http.Header{"X-Olp-Capture": {"none", "none, NONE"}},
		},
		{
			name:    "x-portkey-debug false",
			body:    `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}]}`,
			headers: http.Header{"X-Portkey-Debug": {"false"}},
		},
		{
			name:    "x-portkey-debug false after a proxy value",
			body:    `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}]}`,
			headers: http.Header{"X-Portkey-Debug": {"true", "false"}},
		},
		{
			name:    "x-portkey-debug false in a list",
			body:    `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}]}`,
			headers: http.Header{"X-Portkey-Debug": {"true, FALSE "}},
		},
		{
			name: "OpenAI metadata no-log true",
			body: `{"model":"team-chat","messages":[{"role":"user","content":"secret prompt"}],"metadata":{"no-log":true}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr := capture.NewManager(nil, nil, "", nil, nil)
			route := routeSlug
			mgr.SeedPoliciesForTest(capture.Policy{
				ID: "policy-allow",
				Settings: capture.Settings{
					Route:             &route,
					SampleRatio:       "1",
					Include:           []capture.Include{capture.Input, capture.Output},
					MaxBytes:          65536,
					Enabled:           true,
					AllowClientOptOut: true,
				},
			})
			h, waitDone := harnessWithCompletion(t, Config{}, Options{Capture: mgr})
			upstream := make(chan string, 1)
			h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				upstream <- string(body)
				completion(modelA, "secret answer")(w, r)
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if tc.headers != nil {
				req.Header = tc.headers.Clone()
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			waitDone()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200, body = %s", resp.StatusCode, raw)
			}
			if got := resp.Header.Get("X-OLP-Capture"); got != "bypassed" {
				t.Fatalf("X-OLP-Capture = %q, want %q", got, "bypassed")
			}
			if got := <-upstream; strings.Contains(got, "no-log") {
				t.Fatalf("upstream received the gateway's no-log control: %s", got)
			}
			envs := h.sink.await(t, 1)
			if len(envs) != 1 {
				t.Fatalf("envelopes = %d, want 1", len(envs))
			}
			env := envs[0]
			if env.PayloadCaptured {
				t.Fatal("PayloadCaptured = true, want false")
			}
			if !env.PayloadOptedOut {
				t.Fatal("PayloadOptedOut = false, want true")
			}
			if env.Usage == nil || env.Usage.InputTokens == 0 || env.Usage.OutputTokens == 0 {
				t.Fatalf("expected full token accounting, got usage = %+v", env.Usage)
			}
			if got := captureMetricValue(t, mgr, "olp_capture_queued_total", ""); got != 0 {
				t.Fatalf("olp_capture_queued_total = %v, want 0", got)
			}
			if got := captureMetricValue(t, mgr, "olp_capture_dropped_by_reason_total", "client_opt_out"); got != 1 {
				t.Fatalf("olp_capture_dropped_by_reason_total{reason=client_opt_out} = %v, want 1", got)
			}
		})
	}
}

func TestPerRequestCaptureOptOutStreaming(t *testing.T) {
	t.Parallel()
	mgr := capture.NewManager(nil, nil, "", nil, nil)
	route := routeSlug
	mgr.SeedPoliciesForTest(capture.Policy{
		ID: "policy-stream-allow",
		Settings: capture.Settings{
			Route:             &route,
			SampleRatio:       "1",
			Include:           []capture.Include{capture.Input, capture.Output},
			MaxBytes:          65536,
			Enabled:           true,
			AllowClientOptOut: true,
		},
	})
	h, waitDone := harnessWithCompletion(t, Config{}, Options{Capture: mgr})
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"`+modelA+`","choices":[{"index":0,"delta":{"role":"assistant","content":"secret answer"}}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"`+modelA+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})

	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
		[]byte(`{"model":"team-chat","stream":true,"messages":[{"role":"user","content":"secret prompt"}]}`),
		map[string]string{"X-OLP-Capture": "none"})
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	waitDone()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("X-OLP-Capture"); got != "bypassed" {
		t.Fatalf("X-OLP-Capture = %q, want %q", got, "bypassed")
	}
	envs := h.sink.await(t, 1)
	if len(envs) != 1 || envs[0].PayloadCaptured || !envs[0].PayloadOptedOut {
		t.Fatalf("unexpected envelope capture state: %+v", envs)
	}
	if got := captureMetricValue(t, mgr, "olp_capture_queued_total", ""); got != 0 {
		t.Fatalf("olp_capture_queued_total = %v, want 0", got)
	}
}

func TestPerRequestCaptureOptOutPolicyEnforced(t *testing.T) {
	t.Parallel()
	mgr := capture.NewManager(nil, nil, "", nil, nil)
	route := routeSlug
	mgr.SeedPoliciesForTest(capture.Policy{
		ID: "policy-enforced",
		Settings: capture.Settings{
			Route:             &route,
			SampleRatio:       "1",
			Include:           []capture.Include{capture.Input, capture.Output},
			MaxBytes:          65536,
			Enabled:           true,
			AllowClientOptOut: false,
		},
	})
	h, waitDone := harnessWithCompletion(t, Config{}, Options{Capture: mgr})
	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
		[]byte(`{"model":"team-chat","messages":[{"role":"user","content":"audited prompt"}]}`),
		map[string]string{"X-OLP-Capture": "none"})
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	waitDone()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("X-OLP-Capture"); got != "enforced" {
		t.Fatalf("X-OLP-Capture = %q, want %q", got, "enforced")
	}
	envs := h.sink.await(t, 1)
	if len(envs) != 1 {
		t.Fatalf("envelopes = %d, want 1", len(envs))
	}
	if !envs[0].PayloadCaptured || envs[0].PayloadOptedOut {
		t.Fatalf("got PayloadCaptured=%v PayloadOptedOut=%v, want true/false", envs[0].PayloadCaptured, envs[0].PayloadOptedOut)
	}
	if got := captureMetricValue(t, mgr, "olp_capture_queued_total", ""); got != 1 {
		t.Fatalf("olp_capture_queued_total = %v, want 1", got)
	}
	if got := captureMetricValue(t, mgr, "olp_capture_dropped_by_reason_total", "client_opt_out"); got != 0 {
		t.Fatalf("olp_capture_dropped_by_reason_total{reason=client_opt_out} = %v, want 0", got)
	}
}

func TestPerRequestCaptureInvalidHeaderReturns400(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	for _, value := range []string{"full", "false", "", "none, full"} {
		t.Run("value="+value, func(t *testing.T) {
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
				[]byte(`{"model":"team-chat","messages":[{"role":"user","content":"hi"}]}`),
				map[string]string{"X-OLP-Capture": value})
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body = %s", resp.StatusCode, raw)
			}
			var payload struct {
				Error struct {
					Code  string `json:"code"`
					Param string `json:"param"`
				} `json:"error"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("decode error body: %v (%s)", err, raw)
			}
			if payload.Error.Code != "invalid_request" || payload.Error.Param != "X-OLP-Capture" {
				t.Fatalf("got error %+v, want code=invalid_request param=X-OLP-Capture", payload.Error)
			}
		})
	}
}

func TestPreflightAllowsCaptureOptOutHeaders(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{CORSAllowedOrigins: []string{"https://app.example"}})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, h.server.URL+"/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://app.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	allowed := resp.Header.Get("Access-Control-Allow-Headers")
	for _, want := range []string{"X-OLP-Capture", "x-portkey-debug"} {
		if !strings.Contains(allowed, want) {
			t.Errorf("Access-Control-Allow-Headers missing %q: %q", want, allowed)
		}
	}
	exposed := resp.Header.Get("Access-Control-Expose-Headers")
	if !strings.Contains(exposed, "X-OLP-Capture") {
		t.Errorf("Access-Control-Expose-Headers missing X-OLP-Capture: %q", exposed)
	}
}
