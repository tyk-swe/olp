package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go/eventstream"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	limitadmission "github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestStrictResponsesDefaultToStateless(t *testing.T) {
	h := strictHarnessCfg(t, Config{}, func(snapshot *routing.Snapshot) {
		for id, provider := range snapshot.Providers {
			provider.ProfileID = "compatible-responses"
			snapshot.Providers[id] = provider
		}
	})
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Store *bool }
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Store == nil || *request.Store {
			t.Error("provider did not receive store=false")
		}
		status(http.StatusOK, `{"id":"resp_1","object":"response","model":"model-a","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)(w, r)
	})
	for _, suffix := range []string{"", `,"store":null`, `,"store":true`} {
		response := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(`{"model":"team-chat","input":"hi"`+suffix+"}"), nil)
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if suffix == `,"store":true` {
			if response.StatusCode != 400 || !strings.Contains(string(body), "policy_conflict") {
				t.Fatalf("explicit store = %d %s", response.StatusCode, body)
			}
		} else if response.StatusCode != 200 {
			t.Fatalf("stateless request = %d %s", response.StatusCode, body)
		}
	}
	if h.mock.count("a") != 2 {
		t.Fatalf("provider received %d calls", h.mock.count("a"))
	}
}

func TestModelsFilteredByKey(t *testing.T) {
	h := newHarness(t, Config{})
	list := func(key, path string) (int, map[string]any) {
		resp := h.do(t.Context(), http.MethodGet, path, key, nil, nil)
		defer func() { _ = resp.Body.Close() }()
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body
	}
	if code, body := list(fullKey, "/v1/models"); code != 200 || len(body["data"].([]any)) != 1 || body["data"].([]any)[0].(map[string]any)["id"] != routeSlug {
		t.Fatalf("%d %v", code, body)
	}
	if code, body := list(otherKey, "/v1/models"); code != 200 || len(body["data"].([]any)) != 0 {
		t.Fatalf("restricted key sees %v", body)
	}
	if code, body := list(fullKey, "/v1/models/"+routeSlug); code != 200 || body["owned_by"] != "openllmproxy" {
		t.Fatalf("%d %v", code, body)
	}
	if code, body := list(otherKey, "/v1/models/"+routeSlug); code != 404 || errorCode(t, body) != "route_not_found" {
		t.Fatalf("%d %v", code, body)
	}
	if code, _ := list(fullKey, "/v1/not-enabled"); code != 404 {
		t.Fatalf("unknown endpoint %d", code)
	}
	if code, body := list(fullKey, "/anthropic/v1/models"); code != 200 {
		t.Fatalf("%d %v", code, body)
	} else {
		item := body["data"].([]any)[0].(map[string]any)
		if item["id"] != routeSlug || item["capabilities"] == nil {
			t.Fatalf("anthropic model %v", item)
		}
	}
	if code, body := list(otherKey, "/anthropic/v1/models"); code != 200 || len(body["data"].([]any)) != 0 {
		t.Fatalf("restricted key sees %v", body)
	}
	if code, body := list(fullKey, "/gemini/v1/models"); code != 200 {
		t.Fatalf("%d %v", code, body)
	} else {
		item := body["models"].([]any)[0].(map[string]any)
		if item["name"] != "models/"+routeSlug || item["capabilities"] == nil {
			t.Fatalf("gemini model %v", item)
		}
	}
	if code, body := list(otherKey, "/gemini/v1/models"); code != 200 || len(body["models"].([]any)) != 0 {
		t.Fatalf("restricted key sees %v", body)
	}
}

func TestEmbeddingsRejectInvalidResultIndices(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       int
	}{
		{"complete", `{"index":0,"embedding":[0.5,0]},{"index":1,"embedding":[0.25,0.5]}`, http.StatusOK},
		{"reordered", `{"index":1,"embedding":[0.25,0.5]},{"index":0,"embedding":[0.5,0]}`, http.StatusOK},
		{"missing input", `{"index":0,"embedding":[0.5,0]}`, http.StatusBadGateway},
		{"out of range", `{"index":0,"embedding":[0.5,0]},{"index":2,"embedding":[0.25,0.5]}`, http.StatusBadGateway},
		{"shifted", `{"index":1,"embedding":[0.5,0]},{"index":2,"embedding":[0.25,0.5]}`, http.StatusBadGateway},
		{"duplicate", `{"index":0,"embedding":[0.5,0]},{"index":0,"embedding":[0.25,0.5]}`, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				strictEmbeddings(snapshot)
				route := snapshot.Routes[routeSlug]
				route.MaxAttempts = 1
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", status(http.StatusOK, `{"data":[`+tc.data+`]}`))
			resp := h.do(t.Context(), http.MethodPost, "/v1/embeddings", fullKey, []byte(`{"model":"team-chat","input":["a","b"],"encoding_format":"float"}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d, body %s", resp.StatusCode, tc.want, body)
			}
			if tc.want == http.StatusBadGateway && !strings.Contains(string(body), `"code":"provider_protocol_error"`) {
				t.Fatalf("unexpected rejection %s", body)
			}
			if tc.want == http.StatusOK {
				var result struct {
					Data []struct {
						Index     int       `json:"index"`
						Embedding []float64 `json:"embedding"`
					} `json:"data"`
				}
				if err := json.Unmarshal(body, &result); err != nil || len(result.Data) != 2 {
					t.Fatalf("invalid result %s", body)
				}
				for _, item := range result.Data {
					want := [][]float64{{0.5, 0}, {0.25, 0.5}}[item.Index]
					if !slices.Equal(item.Embedding, want) {
						t.Fatalf("vector identity changed %s", body)
					}
				}
			}
		})
	}
}

func TestEmbeddingsCountTokenIDInputs(t *testing.T) {
	for _, tc := range []struct {
		name, input, data string
		want              int
	}{
		{"batches", `[[1,2],[3,4]]`, `{"index":0,"embedding":[0.5,0]},{"index":1,"embedding":[0.25,0.5]}`, http.StatusOK},
		{"missing batch", `[[1,2],[3,4]]`, `{"index":0,"embedding":[0.5,0]}`, http.StatusBadGateway},
		{"one tokenized input", `[1024,2048]`, `{"index":0,"embedding":[0.5,0]}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				strictEmbeddings(snapshot)
				route := snapshot.Routes[routeSlug]
				route.MaxAttempts = 1
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", status(http.StatusOK, `{"data":[`+tc.data+`]}`))
			resp := h.do(t.Context(), http.MethodPost, "/v1/embeddings", fullKey, []byte(`{"model":"team-chat","input":`+tc.input+`,"encoding_format":"float"}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d, body %s", resp.StatusCode, tc.want, body)
			}
		})
	}
}

func TestResearchStreamFollowsOutagePolicy(t *testing.T) {
	runner, err := scripts.NewRunner(unreachableValkey{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	limiter := limitadmission.NewDurable(runner, nil)
	slots := int64(1)
	authority := keyauthority.Authority{ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{MaxConcurrency: &slots}}
	for _, test := range []struct {
		name       string
		policy     limitadmission.OutagePolicy
		provider   *routing.Limits
		wantRefuse bool
	}{
		{"fail open admits key concurrency", limitadmission.FailOpen, nil, false},
		{"fail closed refuses key concurrency", limitadmission.FailClosed, nil, true},
		{"fail open still refuses provider concurrency", limitadmission.FailOpen, &routing.Limits{MaxConcurrency: &slots}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			admission := quota.NewAdmission(limiter, fleet.New(runner), func() limitadmission.OutagePolicy { return test.policy }, slog.New(slog.DiscardHandler))
			lease, failure := admission.ReserveResearchStream(t.Context(), authority, routeSlug, "service", "provider", test.provider, time.Minute)
			if test.wantRefuse {
				if failure == nil || failure.Code != "distributed_limits_unavailable" {
					t.Fatalf("outage admitted the stream: lease=%v failure=%v", lease, failure)
				}
				return
			}
			if failure != nil {
				t.Fatalf("fail-open installation refused the stream: %v", failure)
			}
			if admission.FailOpenTotal() != 1 {
				t.Fatalf("fail-open total = %d, want 1", admission.FailOpenTotal())
			}
		})
	}
}

func TestBedrockStreamClassifiesRequestEndings(t *testing.T) {
	for _, tc := range []struct {
		name, class, outcome, errorClass string
		overallTimeout                   int64
	}{
		{"client cancelled", ClassCancelled, "cancelled", "client_cancelled", 5000},
		{"overall timeout", ClassTimeout, "failure", "gateway_timeout", 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			metrics := telemetry.NewBusinessMetrics(1000, nil)
			h := newHarness(t, Config{}, Options{Business: metrics})
			h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
				for id, provider := range snapshot.Providers {
					provider.Kind, provider.ProfileID, provider.ProfileRevision, provider.VendorID = "bedrock", "bedrock-converse", connectors.ProfileRevision, ""
					provider.CloudRegion, provider.AuthMode = "us-east-1", "static"
					provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "bedrock", Mode: "streaming"}}
					snapshot.Providers[id] = provider
				}
				route := snapshot.Routes[routeSlug]
				route.OverallTimeout = tc.overallTimeout
				snapshot.Routes[routeSlug] = route
			})
			serveBedrock(t, h)
			started := bedrockEvent(t, "messageStart", map[string]any{"role": "assistant"})
			h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				if err := eventstream.NewEncoder().Encode(w, *started); err != nil {
					t.Error(err)
					return
				}
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			resp := h.do(ctx, http.MethodPost, "/bedrock/model/team-chat/converse-stream", fullKey, []byte(`{"messages":[{"role":"user","content":[{"text":"hello"}]}],"inferenceConfig":{"maxTokens":16}}`), nil)
			defer func() { _ = resp.Body.Close() }()
			if _, err := eventstream.NewDecoder().Decode(resp.Body, nil); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("stream did not start: status=%d err=%v", resp.StatusCode, err)
			}
			if tc.class == ClassCancelled {
				cancel()
			} else {
				_, _ = io.ReadAll(resp.Body)
			}
			env := h.sink.last(t)
			if env.Outcome != tc.outcome || env.ErrorClass != tc.errorClass || len(env.Attempts) != 1 || env.Attempts[0].Class != tc.class {
				t.Fatalf("outcome=%q error=%q attempts=%+v", env.Outcome, env.ErrorClass, env.Attempts)
			}
			if tc.class == ClassCancelled {
				families := gatherBusiness(t, metrics)
				sample := businessSample(t, families, "olp_requests_total", prometheus.Labels{"route": routeSlug, "operation": env.Operation, "error_kind": "cancelled", "status_class": "4xx"})
				if sample.GetCounter().GetValue() != 1 {
					t.Fatalf("cancelled requests = %v", sample)
				}
				duration := businessSample(t, families, "olp_request_duration_seconds", prometheus.Labels{"route": routeSlug, "outcome": "error"})
				if duration.GetHistogram().GetSampleCount() != 1 {
					t.Fatalf("cancelled request duration = %v", duration)
				}
			}
		})
	}
	t.Run("terminal frame could not be delivered", func(t *testing.T) {
		h := newHarness(t, Config{})
		h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
			for id, provider := range snapshot.Providers {
				provider.Kind, provider.VendorID, provider.ProfileID, provider.ProfileRevision = "bedrock", "", "bedrock-converse", connectors.ProfileRevision
				provider.CloudRegion, provider.AuthMode = "us-east-1", "static"
				provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "bedrock", Mode: "streaming"}}
				snapshot.Providers[id] = provider
			}
		})
		mux := bedrockMux(t, h)
		var source bytes.Buffer
		for _, frame := range []*eventstream.Message{
			bedrockEvent(t, "messageStart", map[string]any{"role": "assistant"}),
			bedrockEvent(t, "messageStop", map[string]string{"stopReason": "end_turn"}),
			bedrockMetadata(`{"usage":{"inputTokens":2,"outputTokens":3,"totalTokens":5}}`),
		} {
			if err := eventstream.NewEncoder().Encode(&source, *frame); err != nil {
				t.Fatal(err)
			}
		}
		h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			_, _ = w.Write(source.Bytes())
		})
		req := httptest.NewRequest(http.MethodPost, "/bedrock/model/team-chat/converse-stream", strings.NewReader(`{"messages":[{"role":"user","content":[{"text":"hello"}]}],"inferenceConfig":{"maxTokens":16}}`))
		req.Header.Set("Authorization", "Bearer "+fullKey)
		req.Header.Set("Content-Type", "application/json")
		writer := &bedrockFrameWriter{ResponseRecorder: httptest.NewRecorder()}
		mux.ServeHTTP(writer, req)
		h.sink.mu.Lock()
		defer h.sink.mu.Unlock()
		if len(h.sink.envs) != 1 {
			t.Fatalf("terminal envelopes=%d, want 1", len(h.sink.envs))
		}
		env := h.sink.envs[0]
		if env.Outcome != "cancelled" || env.ErrorClass != "client_cancelled" || !env.Committed || len(env.Attempts) != 1 {
			t.Fatalf("terminal envelope=%+v", env)
		}
		attempt := env.Attempts[0]
		if attempt.Class != ClassCancelled || !attempt.UsageComplete || attempt.Usage == nil || attempt.Usage.InputTokens != 2 || attempt.Usage.OutputTokens != 3 {
			t.Fatalf("validated provider result was lost: %+v", attempt)
		}
	})
}

type bedrockFrameWriter struct {
	*httptest.ResponseRecorder
}

func (w *bedrockFrameWriter) SetReadDeadline(time.Time) error  { return nil }
func (w *bedrockFrameWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *bedrockFrameWriter) Write(body []byte) (int, error) {
	if bytes.Contains(body, []byte("metadata")) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(body)
}

func TestModerationRejectsIncompleteDecisions(t *testing.T) {
	const valid = `{"flagged":false,"categories":{"fixture":false},"category_scores":{"fixture":0.01}}`
	const batch = `["first","second"]`
	for _, tc := range []struct {
		name, input, results string
		want                 int
	}{
		{"complete batch", batch, valid + "," + valid, http.StatusOK},
		{"single text", `"first"`, valid, http.StatusOK},
		{"joint multimodal", `[{"type":"text","text":"first"},{"type":"text","text":"second"}]`, valid, http.StatusOK},
		{"missing result", batch, valid, http.StatusBadGateway},
		{"extra result", batch, valid + "," + valid + "," + valid, http.StatusBadGateway},
		{"null flag", batch, `{"flagged":null,"categories":{"fixture":false},"category_scores":{"fixture":0.01}},` + valid, http.StatusBadGateway},
		{"null category", batch, `{"flagged":false,"categories":{"fixture":null},"category_scores":{"fixture":0.01}},` + valid, http.StatusBadGateway},
		{"null score", batch, `{"flagged":false,"categories":{"fixture":false},"category_scores":{"fixture":null}},` + valid, http.StatusBadGateway},
		{"mismatched categories", batch, `{"flagged":false,"categories":{"fixture":false},"category_scores":{"other":0.01}},` + valid, http.StatusBadGateway},
		{"empty categories", batch, `{"flagged":false,"categories":{},"category_scores":{}},` + valid, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				for id, provider := range snapshot.Providers {
					provider.Kind, provider.ProfileID, provider.ProfileRevision = "openai", "openai-chat", connectors.ProfileRevision
					provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "moderation", Surface: "openai", Mode: "unary"}}
					snapshot.Providers[id] = provider
				}
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{"moderation"}
				route.MaxAttempts = 1
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", status(http.StatusOK, `{"id":"modr-fixture","model":"model-a","results":[`+tc.results+`]}`))
			resp := h.do(t.Context(), http.MethodPost, "/v1/moderations", fullKey, []byte(`{"model":"team-chat","input":`+tc.input+`}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d, body %s", resp.StatusCode, tc.want, body)
			}
			if tc.want == http.StatusBadGateway && !strings.Contains(string(body), `"code":"provider_protocol_error"`) {
				t.Fatalf("unexpected rejection %s", body)
			}
			if tc.want == http.StatusOK {
				var result struct {
					Results json.RawMessage `json:"results"`
					Model   string          `json:"model"`
				}
				if json.Unmarshal(body, &result) != nil || string(result.Results) != "["+tc.results+"]" || result.Model != routeSlug {
					t.Fatalf("valid decisions changed %s", body)
				}
			}
		})
	}
}

func TestBraveSearchRejectsNonObjectResponses(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		want           int
	}{
		{"null", `null`, http.StatusBadGateway},
		{"array", `[]`, http.StatusBadGateway},
		{"string", `"not a result"`, http.StatusBadGateway},
		{"boolean", `false`, http.StatusBadGateway},
		{"number", `1`, http.StatusBadGateway},
		{"omitted web", `{"type":"search","query":{"original":"test"}}`, http.StatusOK},
		{"empty results", `{"type":"search","web":{"results":[]}}`, http.StatusOK},
		{"null web", `{"type":"search","web":null}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
				for id, provider := range snapshot.Providers {
					provider.VendorID = "brave"
					provider.ProfileID, provider.ProfileRevision = "brave-search", connectors.ProfileRevision
					provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "search", Surface: "openai", Mode: "unary"}}
					snapshot.Providers[id] = provider
				}
				route := snapshot.Routes[routeSlug]
				route.Operations, route.MaxAttempts = []string{"search"}, 1
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", status(http.StatusOK, tc.response))
			resp := h.do(t.Context(), http.MethodPost, "/v1/search", fullKey, []byte(`{"query":"test","max_results":1}`), map[string]string{"X-OLP-Route": routeSlug})
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("provider=%s status=%d body=%s", tc.response, resp.StatusCode, body)
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == http.StatusBadGateway && !strings.Contains(string(body), `"code":"fidelity_protocol_violation"`) {
				t.Fatalf("unexpected rejection: %s", body)
			}
		})
	}
}

func BenchmarkUnaryRequest(b *testing.B) {
	runUnaryRequest(b, func(next http.Handler) http.Handler { return next })
}

func BenchmarkUnaryTraceRetention(b *testing.B) {
	for _, tc := range []struct {
		name     string
		endpoint string
		keep     bool
	}{{"tracing_off", "", false}, {"ratio_only", "http://127.0.0.1:1/v1/traces", false}, {"retain_errors", "http://127.0.0.1:1/v1/traces", true}} {
		b.Run(tc.name, func(b *testing.B) {
			cfg := telemetry.Config{Endpoint: tc.endpoint, SampleRatio: 0, Retention: telemetry.Retention{KeepErrors: tc.keep}}
			traces, err := telemetry.Install(cfg, func(string) (string, bool) { return "", false })
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := traces.Shutdown(context.Background()); err != nil {
					b.Error(err)
				}
			})
			runUnaryRequest(b, traces.Middleware("benchmark"))
		})
	}
}

func runUnaryRequest(b *testing.B, wrap func(http.Handler) http.Handler) {
	h := newHarnessWrapped(b, Config{}, wrap, Options{Business: telemetry.NewBusinessMetrics(20000, nil)})
	b.ReportAllocs()
	body := []byte(`{"model":"team-chat","messages":[{"role":"user","content":"hi"}]}`)
	for b.Loop() {
		resp := h.do(b.Context(), http.MethodPost, "/v1/chat/completions", fullKey, body, nil)
		_, err := io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			b.Fatalf("status %d, read %v", resp.StatusCode, err)
		}
	}
}

func gatherBusiness(t *testing.T, metrics *telemetry.BusinessMetrics) []*dto.MetricFamily {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metrics)
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	return families
}

func businessSample(t *testing.T, families []*dto.MetricFamily, name string, want prometheus.Labels) *dto.Metric {
	t.Helper()
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, sample := range family.GetMetric() {
			labels := prometheus.Labels{}
			for _, label := range sample.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if maps.Equal(labels, want) {
				return sample
			}
		}
	}
	t.Fatalf("missing %s with labels %v", name, want)
	return nil
}

func TestAttemptPrepareCountTokensFraming(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	route := routing.Route{
		ID:         uuid.NewString(),
		Slug:       routeSlug,
		Operations: []string{"token_count"},
		Fidelity:   routing.RouteFidelity{Mode: routing.FidelityTransformed},
	}

	vertexProvider := &routing.Provider{
		ID:         uuid.NewString(),
		Name:       "vertex",
		Enabled:    true,
		RevisionID: uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            connectors.KindVertexAI,
			ProfileID:       "vertex-gemini",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://127.0.0.1:443/v1/projects/p/locations/us-central1/publishers/google",
			AuthMode:        connectors.AuthADC,
			CloudProject:    "p",
			CloudRegion:     "us-central1",
		},
	}
	geminiProvider := &routing.Provider{
		ID:         uuid.NewString(),
		Name:       "gemini",
		Enabled:    true,
		RevisionID: uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            connectors.KindGemini,
			ProfileID:       "gemini-generation",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://127.0.0.1:443/v1beta",
			AuthMode:        connectors.AuthAPIKey,
		},
	}

	const upstreamModel = "gemini-2.5-flash"
	for _, tc := range []struct {
		name        string
		provider    *routing.Provider
		family      wire.Format
		body        string
		wantWrapped bool
	}{
		{
			name:        "vertex-gemini translated from OpenAI input_tokens",
			provider:    vertexProvider,
			family:      wire.InputTokens,
			body:        `{"model":"team-chat","input":"hello world"}`,
			wantWrapped: false,
		},
		{
			name:        "vertex-gemini translated from Anthropic count_tokens",
			provider:    vertexProvider,
			family:      wire.AnthropicCount,
			body:        `{"model":"team-chat","messages":[{"role":"user","content":"hello world"}]}`,
			wantWrapped: false,
		},
		{
			name:        "vertex-gemini from Gemini countTokens wrapped payload",
			provider:    vertexProvider,
			family:      wire.GeminiCount,
			body:        `{"generateContentRequest":{"model":"models/team-chat","contents":[{"role":"user","parts":[{"text":"hello world"}]}]}}`,
			wantWrapped: false,
		},
		{
			name:        "vertex-gemini from Gemini countTokens top-level contents",
			provider:    vertexProvider,
			family:      wire.GeminiCount,
			body:        `{"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}`,
			wantWrapped: false,
		},
		{
			name:        "direct gemini keeps generateContentRequest wrapper",
			provider:    geminiProvider,
			family:      wire.InputTokens,
			body:        `{"model":"team-chat","input":"hello world"}`,
			wantWrapped: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := protocols.Parse(tc.family, []byte(tc.body), routeSlug)
			if err != nil {
				t.Fatalf("Parse(%s): %v", tc.family, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			x := &Run{
				Identity: Identity{family: tc.family},
				Plan:     RoutePlan{Leg: RouteLeg{Route: &route}},
				model:    modelInput{generation: generationCall{parsed: parsed}},
			}
			target := routing.Attempt{
				TargetID:      uuid.NewString(),
				ProviderID:    tc.provider.ID,
				UpstreamModel: upstreamModel,
				Timeout:       2 * time.Second,
			}
			run, _ := h.gateway.Execute.newAttemptRun(ctx, x, target, tc.provider, routing.Slot{}, events.AttemptFact{})
			plan, end := run.prepare()
			if end != nil {
				t.Fatalf("prepare() failed with class %s: %+v", end.class, end.failure)
			}
			defer plan.release()

			var payload map[string]any
			if err := json.Unmarshal(plan.body, &payload); err != nil {
				t.Fatalf("unmarshal prepared body: %v (%s)", err, plan.body)
			}
			if tc.wantWrapped {
				inner, ok := payload["generateContentRequest"].(map[string]any)
				if !ok {
					t.Fatalf("expected generateContentRequest wrapper, got %s", plan.body)
				}
				if gotModel := inner["model"]; gotModel != "models/"+upstreamModel {
					t.Fatalf("inner model = %v, want %q", gotModel, "models/"+upstreamModel)
				}
				if _, hasContents := inner["contents"]; !hasContents {
					t.Fatalf("expected contents inside generateContentRequest, got %s", plan.body)
				}
				return
			}
			if _, hasWrapper := payload["generateContentRequest"]; hasWrapper {
				t.Fatalf("expected Vertex AI countTokens body to be unwrapped, got %s", plan.body)
			}
			if _, hasModel := payload["model"]; hasModel {
				t.Fatalf("expected Vertex AI countTokens body to omit model, got %s", plan.body)
			}
			if _, hasContents := payload["contents"]; !hasContents {
				t.Fatalf("expected top-level contents in Vertex AI countTokens body, got %s", plan.body)
			}
		})
	}
}

func TestStrictResponsesWildcardModel(t *testing.T) {
	t.Parallel()
	h := strictHarnessCfg(t, Config{}, func(snapshot *routing.Snapshot) {
		for id, provider := range snapshot.Providers {
			provider.ProfileID = "compatible-responses"
			snapshot.Providers[id] = provider
		}
		route := snapshot.Routes[routeSlug]
		delete(snapshot.Routes, routeSlug)
		route.Slug = "team/*"
		route.Targets = route.Targets[:1]
		route.Targets[0].ProviderModel = "model-*"
		snapshot.Routes[route.Slug] = route
	})
	h.mock.set("a", status(http.StatusOK, `{"id":"resp_1","object":"response","model":"model-a","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	response := h.do(t.Context(), http.MethodPost, "/v1/responses", fullKey, []byte(`{"model":"team/a","input":"hi","store":false}`), nil)
	defer func() { _ = response.Body.Close() }()
	var reply struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(response.Body).Decode(&reply); err != nil || response.StatusCode != http.StatusOK || reply.Model != "team/a" {
		t.Fatalf("strict response status %d, model %q, error %v", response.StatusCode, reply.Model, err)
	}
}

func TestBedrockConversePreCommitErrorPreservationAndStatusForwarding(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		upstreamStatus int
		upstreamHeader http.Header
		upstreamBody   string
		wantStatus     int
		wantErrorType  string
		wantCode       string
		wantRetryAfter string
		wantMessageSub string
		forbidSub      string
	}{
		{
			name:           "424 ModelErrorException forwarded",
			upstreamStatus: http.StatusFailedDependency,
			upstreamHeader: http.Header{"X-Amzn-Errortype": {"ModelErrorException:http://internal.amazon.com/coral/"}},
			upstreamBody:   `{"message":"Model failed with test-bedrock-secret-for-cache"}`,
			wantStatus:     http.StatusFailedDependency,
			wantErrorType:  "ModelErrorException",
			wantCode:       "ModelErrorException",
			wantMessageSub: "Model failed with [REDACTED]",
			forbidSub:      "test-bedrock-secret-for-cache",
		},
		{
			name:           "408 ModelTimeoutException forwarded",
			upstreamStatus: http.StatusRequestTimeout,
			upstreamHeader: http.Header{"X-Amzn-Errortype": {"ModelTimeoutException:"}},
			upstreamBody:   `{"message":"Model timed out"}`,
			wantStatus:     http.StatusRequestTimeout,
			wantErrorType:  "ModelTimeoutException",
			wantCode:       "ModelTimeoutException",
			wantMessageSub: "Model timed out",
		},
		{
			name:           "402 ServiceQuotaExceededException forwarded",
			upstreamStatus: http.StatusPaymentRequired,
			upstreamHeader: http.Header{"X-Amzn-Errortype": {"ServiceQuotaExceededException:"}},
			upstreamBody:   `{"message":"Quota exceeded"}`,
			wantStatus:     http.StatusPaymentRequired,
			wantErrorType:  "ServiceQuotaExceededException",
			wantCode:       "ServiceQuotaExceededException",
			wantMessageSub: "Quota exceeded",
		},
		{
			name:           "429 ModelNotReadyException preserves code and Retry-After",
			upstreamStatus: http.StatusTooManyRequests,
			upstreamHeader: http.Header{
				"X-Amzn-Errortype": {"com.amazonaws.bedrock#ModelNotReadyException"},
				"Retry-After":      {"7"},
			},
			upstreamBody:   `{"message":"Model is loading"}`,
			wantStatus:     http.StatusTooManyRequests,
			wantErrorType:  "ModelNotReadyException",
			wantCode:       "ModelNotReadyException",
			wantRetryAfter: "7",
			wantMessageSub: "Model is loading",
		},
		{
			name:           "500 ModelErrorException maps to 502 while preserving exception type",
			upstreamStatus: http.StatusInternalServerError,
			upstreamHeader: http.Header{"X-Amzn-Errortype": {"ModelErrorException:"}},
			upstreamBody:   `{"message":"Internal model fault"}`,
			wantStatus:     http.StatusBadGateway,
			wantErrorType:  "ModelErrorException",
			wantCode:       "ModelErrorException",
			wantMessageSub: "Internal model fault",
		},
		{
			name:           "401 credential failure isolated as 502 InternalServerException",
			upstreamStatus: http.StatusUnauthorized,
			upstreamHeader: http.Header{"X-Amzn-Errortype": {"UnrecognizedClientException:"}},
			upstreamBody:   `{"message":"Invalid AWS security token"}`,
			wantStatus:     http.StatusBadGateway,
			wantErrorType:  "InternalServerException",
			wantCode:       "upstream_authentication_failed",
			forbidSub:      "Invalid AWS security token",
		},
		{
			name:           "403 credential failure isolated as 502 InternalServerException",
			upstreamStatus: http.StatusForbidden,
			upstreamHeader: http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			upstreamBody:   `{"message":"Role not authorized"}`,
			wantStatus:     http.StatusBadGateway,
			wantErrorType:  "InternalServerException",
			wantCode:       "upstream_permission_denied",
			forbidSub:      "Role not authorized",
		},
	}

	for _, endpoint := range []struct {
		name string
		path string
		mode string
	}{
		{name: "converse", path: "/bedrock/model/team-chat/converse", mode: "unary"},
		{name: "converse-stream", path: "/bedrock/model/team-chat/converse-stream", mode: "streaming"},
	} {
		for _, tc := range cases {
			t.Run(endpoint.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t, Config{})
				h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
					for id, provider := range snapshot.Providers {
						provider.Kind, provider.ProfileID, provider.ProfileRevision, provider.VendorID = "bedrock", "bedrock-converse", connectors.ProfileRevision, ""
						provider.CloudRegion, provider.AuthMode = "us-east-1", "static"
						provider.Capabilities = []routing.Capability{
							{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "bedrock", Mode: "unary"},
							{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "bedrock", Mode: "streaming"},
						}
						snapshot.Providers[id] = provider
					}
					route := snapshot.Routes[routeSlug]
					route.Targets = route.Targets[:1]
					route.Retry = nil
					snapshot.Routes[routeSlug] = route
				})
				serveBedrock(t, h)
				h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
					for k, vals := range tc.upstreamHeader {
						for _, v := range vals {
							w.Header().Add(k, v)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.upstreamStatus)
					_, _ = io.WriteString(w, tc.upstreamBody)
				})
				resp := h.do(t.Context(), http.MethodPost, endpoint.path, fullKey, []byte(`{"messages":[{"role":"user","content":[{"text":"hello"}]}],"inferenceConfig":{"maxTokens":16}}`), nil)
				defer func() { _ = resp.Body.Close() }()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body: %s)", resp.StatusCode, tc.wantStatus, raw)
				}
				if got := resp.Header.Get("X-Amzn-Errortype"); got != tc.wantErrorType {
					t.Fatalf("X-Amzn-Errortype = %q, want %q", got, tc.wantErrorType)
				}
				if got := resp.Header.Get("Retry-After"); got != tc.wantRetryAfter {
					t.Fatalf("Retry-After = %q, want %q", got, tc.wantRetryAfter)
				}
				var payload struct {
					Message string `json:"message"`
					Code    string `json:"code"`
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Fatalf("unmarshal body %q: %v", raw, err)
				}
				if payload.Code != tc.wantCode {
					t.Fatalf("body.code = %q, want %q", payload.Code, tc.wantCode)
				}
				if tc.wantMessageSub != "" && !strings.Contains(payload.Message, tc.wantMessageSub) {
					t.Fatalf("body.message = %q, want substring %q", payload.Message, tc.wantMessageSub)
				}
				if tc.forbidSub != "" && strings.Contains(string(raw), tc.forbidSub) {
					t.Fatalf("body leaked %q: %s", tc.forbidSub, raw)
				}
			})
		}
	}

	t.Run("non-Bedrock OpenAI surface backed by Bedrock keeps generic gateway fault codes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			upstreamStatus int
			errorType      string
			wantStatus     int
			wantCode       string
		}{
			{
				name:           "424 ModelErrorException keeps upstream_rejected",
				upstreamStatus: http.StatusFailedDependency,
				errorType:      "ModelErrorException:",
				wantStatus:     http.StatusFailedDependency,
				wantCode:       "upstream_rejected",
			},
			{
				name:           "429 ModelNotReadyException keeps upstream_rate_limit",
				upstreamStatus: http.StatusTooManyRequests,
				errorType:      "ModelNotReadyException:",
				wantStatus:     http.StatusTooManyRequests,
				wantCode:       "upstream_rate_limit",
			},
			{
				name:           "500 ModelErrorException keeps upstream_unavailable",
				upstreamStatus: http.StatusInternalServerError,
				errorType:      "ModelErrorException:",
				wantStatus:     http.StatusBadGateway,
				wantCode:       "upstream_unavailable",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t, Config{})
				h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
					for id, provider := range snapshot.Providers {
						provider.Kind, provider.ProfileID, provider.ProfileRevision, provider.VendorID = "bedrock", "bedrock-converse", connectors.ProfileRevision, ""
						provider.CloudRegion, provider.AuthMode = "us-east-1", "static"
						provider.Capabilities = []routing.Capability{
							{Model: provider.Capabilities[0].Model, Operation: "generation", Surface: "openai", Mode: "unary"},
						}
						snapshot.Providers[id] = provider
					}
					route := snapshot.Routes[routeSlug]
					route.Targets = route.Targets[:1]
					route.Retry = nil
					snapshot.Routes[routeSlug] = route
				})
				credentials := map[string][]byte{}
				for _, provider := range h.rt.release.Snapshot().Providers() {
					credentials[*provider.ActiveCredential] = []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"test-bedrock-secret-for-cache"}`)
				}
				var relErr error
				h.rt.release, relErr = release.NewRelease(h.rt.release.ID, h.rt.release.Sequence, h.rt.release.Snapshot().Clone(), credentials)
				if relErr != nil {
					t.Fatal(relErr)
				}
				h.mock.set("a", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Amzn-Errortype", tc.errorType)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.upstreamStatus)
					_, _ = io.WriteString(w, `{"message":"bedrock failed"}`)
				})
				resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(`{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`), nil)
				defer func() { _ = resp.Body.Close() }()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body: %s)", resp.StatusCode, tc.wantStatus, raw)
				}
				if got := resp.Header.Get("X-Amzn-Errortype"); got != "" {
					t.Fatalf("X-Amzn-Errortype = %q, want empty on OpenAI surface", got)
				}
				var payload struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Fatalf("unmarshal body %q: %v", raw, err)
				}
				if payload.Error.Code != tc.wantCode {
					t.Fatalf("error.code = %q, want %q", payload.Error.Code, tc.wantCode)
				}
			})
		}
	})
}
