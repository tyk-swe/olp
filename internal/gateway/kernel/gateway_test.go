package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	limitadmission "github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestBrowserDelegationPreflightAllowsConsent(t *testing.T) {
	const origin = "https://client.example"
	h := newHarness(t, Config{CORSAllowedOrigins: []string{"https://*.example"}})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, h.server.URL+"/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "x-olp-delegation-consent, x-client-extension")
	resp, err := h.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != origin ||
		resp.Header.Get("Access-Control-Allow-Headers") != req.Header.Get("Access-Control-Request-Headers") {
		t.Fatalf("delegated request cannot pass preflight: %d, %v", resp.StatusCode, resp.Header)
	}
}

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

func TestTransformedGenerationHonorsProviderFetchedDocuments(t *testing.T) {
	t.Parallel()
	const documentURL = "https://example.test/report.pdf"
	const request = `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"` + documentURL + `"}}]}],"generationConfig":{"maxOutputTokens":16}}`
	h := newHarness(t, Config{})
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		document, err := oif.ParseJSON(body, oif.Limits{})
		if err != nil {
			t.Error(err)
			return
		}
		source, _ := document.Lookup("/messages/0/content/0/source/url")
		if got, _ := source.Chars(); got != documentURL {
			t.Errorf("upstream document URL = %q, want %q", got, documentURL)
		}
		status(http.StatusOK, `{"id":"msg_1","type":"message","role":"assistant","model":"model-a","content":[{"type":"text","text":"received"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`)(w, r)
	})
	for _, allow := range []bool{false, true} {
		h.republish(func(snapshot *routing.Snapshot, provider, _ routing.Provider) {
			provider.Kind, provider.ProfileID, provider.ProfileRevision = connectors.KindAnthropic, "anthropic-messages", connectors.ProfileRevision
			provider.Capabilities = []routing.Capability{{Model: modelA, Operation: "generation", Surface: "gemini", Mode: "unary"}}
			snapshot.Providers[provider.ID] = provider
			route := snapshot.Routes[routeSlug]
			route.Targets = route.Targets[:1]
			route.ProviderFetchedDocuments = allow
			snapshot.Routes[routeSlug] = route
		})
		resp := h.do(t.Context(), http.MethodPost, "/gemini/v1beta/models/"+routeSlug+":generateContent", fullKey, []byte(request), nil)
		body, err := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		if !allow {
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "provider_fetched_documents") || h.mock.count("a") != 0 {
				t.Fatalf("opt-out returned %d, upstream calls %d: %s", resp.StatusCode, h.mock.count("a"), body)
			}
			continue
		}
		if resp.StatusCode != http.StatusOK || h.mock.count("a") != 1 {
			t.Fatalf("opt-in returned %d, upstream calls %d: %s", resp.StatusCode, h.mock.count("a"), body)
		}
	}
}

func TestTransformedRerankPreservesDocumentIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		result  string
		status  int
		wantDoc string
	}{
		{"normalized string document", `{"index":0,"relevance_score":0.5,"document":"first (truncated)"}`, http.StatusOK, "first (truncated)"},
		{"normalized object document", `{"index":0,"relevance_score":0.5,"document":{"text":"first (truncated)"}}`, http.StatusOK, "first (truncated)"},
		{"raw logit score", `{"index":0,"relevance_score":-2.5,"document":"first"}`, http.StatusOK, "first"},
		{"null score", `{"index":0,"relevance_score":null,"document":"first"}`, http.StatusBadGateway, ""},
		{"zero score", `{"index":0,"relevance_score":0,"document":"first"}`, http.StatusOK, "first"},
		{"matching object", `{"index":0,"relevance_score":0.5,"document":{"text":"first"}}`, http.StatusOK, "first"},
		{"omitted document", `{"index":0,"relevance_score":0.5}`, http.StatusOK, "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, _, _ routing.Provider) {
				for id, provider := range snapshot.Providers {
					provider.VendorID = "cohere"
					provider.Capabilities = []routing.Capability{{Model: provider.Capabilities[0].Model, Operation: "rerank", Surface: "openai", Mode: "unary"}}
					snapshot.Providers[id] = provider
				}
				route := snapshot.Routes[routeSlug]
				route.Operations, route.MaxAttempts = []string{"rerank"}, 1
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"results":[`+tc.result+`]}`)
			})
			resp := h.do(t.Context(), http.MethodPost, "/v1/rerank", fullKey, []byte(`{"model":"team-chat","query":"q","documents":["first","second"],"top_n":1,"return_documents":true}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d, body %s", resp.StatusCode, tc.status, body)
			}
			if tc.status == http.StatusBadGateway && !strings.Contains(string(body), `"code":"provider_protocol_error"`) {
				t.Fatalf("unexpected rejection: %s", body)
			}
			if tc.status == http.StatusOK && !strings.Contains(string(body), `"document":"`+tc.wantDoc+`"`) {
				t.Fatalf("document identity lost: %s", body)
			}
		})
	}
}

func TestTransformedEmbeddingsRejectIncompleteVectors(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		want           int
	}{
		{"complete", `{"embeddings":[{"values":[0.5,0.25]},{"values":[0.25,0.5]}]}`, http.StatusOK},
		{"missing input", `{"embeddings":[{"values":[0.5,0.25]}]}`, http.StatusBadGateway},
		{"extra input", `{"embeddings":[{"values":[0.5,0.25]},{"values":[0.25,0.5]},{"values":[1,1]}]}`, http.StatusBadGateway},
		{"null coordinate", `{"embeddings":[{"values":[0.5,null]},{"values":[0.25,0.5]}]}`, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				strictEmbeddings(snapshot)
				for id, provider := range snapshot.Providers {
					provider.Kind, provider.ProfileID, provider.ProfileRevision = "gemini", "gemini-generation", connectors.ProfileRevision
					snapshot.Providers[id] = provider
				}
				route := snapshot.Routes[routeSlug]
				route.MaxAttempts = 1
				snapshot.Routes[routeSlug] = route
			})
			h.mock.set("a", status(http.StatusOK, tc.response))
			resp := h.do(t.Context(), http.MethodPost, "/v1/embeddings", fullKey, []byte(`{"model":"team-chat","input":["a","b"],"encoding_format":"float"}`), nil)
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

func TestStrictEmbeddingSelectorsCountSourceTokens(t *testing.T) {
	selector := func(tag string, when routing.Predicate) routing.Selector {
		return routing.Selector{ID: tag, When: when, Tags: []string{tag}}
	}
	for _, tc := range []struct {
		name         string
		selectors    []routing.Selector
		wantA, wantB int
	}{
		{"above short limit", []routing.Selector{
			selector("short", routing.Predicate{MaxInputTokens: new(int64(1))}),
			selector("long", routing.Predicate{MinInputTokens: new(int64(2))}),
		}, 0, 1},
		{"exactly three tokens", []routing.Selector{
			selector("short", routing.Predicate{MinInputTokens: new(int64(3)), MaxInputTokens: new(int64(3))}),
			selector("long", routing.Predicate{}),
		}, 1, 0},
		{"operation only", []routing.Selector{selector("long", routing.Predicate{Operations: []string{"embeddings"}})}, 0, 1},
		{"no output bound", []routing.Selector{selector("long", routing.Predicate{MaxOutputTokens: new(int64(1))})}, 1, 0},
		{"no selectors", nil, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := strictHarness(t, func(s *routing.Snapshot) {
				strictEmbeddings(s)
				route := s.Routes[routeSlug]
				route.Targets[0].Tags = []string{"short"}
				route.Targets[1].Tags = []string{"long"}
				route.Selectors = tc.selectors
				s.Routes[routeSlug] = route
			})
			const reply = `{"data":[{"index":0,"embedding":[0.5,0]}]}`
			h.mock.set("a", status(http.StatusOK, reply))
			h.mock.set("b", status(http.StatusOK, reply))
			resp := h.do(t.Context(), http.MethodPost, "/v1/embeddings", fullKey, []byte(`{"model":"team-chat","input":[1024,2048],"encoding_format":"float"}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != reply {
				t.Fatalf("embedding = %d %s, %v", resp.StatusCode, body, err)
			}
			if a, b := h.mock.count("a"), h.mock.count("b"); a != tc.wantA || b != tc.wantB {
				t.Fatalf("short/long calls = %d/%d, want %d/%d", a, b, tc.wantA, tc.wantB)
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

func TestAcceptedOCRIsNeverSubmittedAgainAfterPollingFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"poll unauthorized", http.StatusUnauthorized, `{"error":{"message":"authentication failed"}}`},
		{"analysis failed", http.StatusOK, `{"status":"failed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
				route := snapshot.Routes[routeSlug]
				route.Operations = []string{"ocr"}
				snapshot.Routes[routeSlug] = route
				for index, provider := range []routing.Provider{a, b} {
					provider.Endpoint = h.upstream.URL + "/" + provider.Name
					provider.VendorID = "azure-document-intelligence"
					provider.ProfileID, provider.ProfileRevision = "azure-document-intelligence-ocr", connectors.ProfileRevision
					provider.Capabilities = []routing.Capability{{Model: route.Targets[index].ProviderModel, Operation: "ocr", Surface: "openai", Mode: "unary"}}
					snapshot.Providers[provider.ID] = provider
				}
			})
			h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.Header().Set("Operation-Location", h.upstream.URL+"/a/results/1")
					w.WriteHeader(http.StatusAccepted)
					return
				}
				status(tc.status, tc.body)(w, r)
			})
			resp := h.do(t.Context(), http.MethodPost, "/v1/ocr", fullKey, []byte(`{"model":"team-chat","document":{"type":"document_url","document_url":"data:application/pdf;base64,YQ=="}}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusBadGateway || h.mock.count("a") != 2 || h.mock.count("b") != 0 {
				t.Fatalf("OCR returned %d %s, error %v, calls = %d and %d", resp.StatusCode, body, err, h.mock.count("a"), h.mock.count("b"))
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

func TestStrictPreparationKeepsTargetsAndSourcesSeparate(t *testing.T) {
	for _, native := range []bool{false, true} {
		name := "generation"
		configure := (func(*routing.Snapshot))(nil)
		if native {
			name, configure = "native operation", strictEmbeddings
		}
		t.Run(name, func(t *testing.T) {
			h := strictHarness(t, configure)
			route := h.rt.release.Snapshot().Route(routeSlug)
			target := route.Targets[0]
			provider := h.rt.release.Snapshot().Provider(target.ProviderID)
			family := wire.Chat
			if native {
				family = wire.Embeddings
			}
			x := &Run{Identity: Identity{release: h.rt.release}.identify(family, "", "", ""), Plan: RoutePlan{Leg: RouteLeg{Route: &route}}}
			x.Caller.authority = h.rt.keys[fullKey]
			for _, text := range []string{"first", "second"} {
				body := []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}]}`, routeSlug, text))
				if native {
					body = []byte(fmt.Sprintf(`{"model":%q,"input":%q}`, routeSlug, text))
					if x.model.unary == nil {
						selected, err := h.gateway.Inference.selectUnary(x, wire.Embeddings, "", body, "", "")
						if err != nil || !selected {
							t.Fatalf("select operation = %t, error = %v", selected, err)
						}
					} else {
						source, err := unary.Parse("openai-embeddings", body, 64<<10)
						if err != nil {
							t.Fatal(err)
						}
						x.model.unary.source = source
					}
				} else {
					parsed, err := protocols.Parse(wire.Chat, body, routeSlug)
					if err != nil {
						t.Fatal(err)
					}
					x.model.generation.parsed = parsed
				}
				if _, err := x.preparation().prepareCandidate(&provider, target.ID, target.ProviderModel); err != nil {
					t.Fatal(err)
				}
				if _, err := x.preparation().prepareCandidate(&provider, "missing-target", target.ProviderModel); err == nil {
					t.Fatal("a target without a compiled contract reused another target's preparation")
				}
				var preparedBody []byte
				if native {
					plan, err := x.preparation().unaryPlan(&provider, target.ID, target.ProviderModel)
					if err != nil {
						t.Fatal(err)
					}
					preparedBody = plan.Body()
				} else {
					prepared, err := x.preparation().generationRequest(&provider, target.ID, target.ProviderModel)
					if err != nil {
						t.Fatal(err)
					}
					preparedBody = prepared.document.Bytes()
				}
				if !bytes.Contains(preparedBody, []byte(text)) {
					t.Fatalf("prepared request does not contain current input %q: %s", text, preparedBody)
				}
			}
		})
	}
}

func TestRealtimeCallAdmissionHonorsRequestedPriority(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, defaultPriority, header, expected string }{
		{"caller critical", "normal", `{"priority":"critical"}`, "critical"},
		{"key critical", "critical", "", "critical"},
		{"normal", "normal", "", "normal"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := concurrency.NewPool(1).Queue(2, 2*time.Second)
			management := concurrency.NewPool(1)
			outer := &concurrency.Public{Inference: pool, Management: management, InferenceEnabled: true, Reject: func(w http.ResponseWriter, _ *http.Request, _ string) { w.WriteHeader(503) }}
			h := newHarnessWrapped(t, Config{}, outer.Wrap)
			critical := "critical"
			authority := h.rt.keys[fullKey]
			authority.Policy.MaxPriority = &critical
			authority.Policy.Priority = &test.defaultPriority
			h.rt.keys[fullKey] = authority
			registry := prometheus.NewRegistry()
			registry.MustRegister(concurrency.Metrics(pool, management))
			depth := func() map[string]float64 {
				families, e := registry.Gather()
				if e != nil {
					t.Fatal(e)
				}
				out := map[string]float64{}
				for _, f := range families {
					if f.GetName() != "olp_admission_queue_depth" {
						continue
					}
					for _, m := range f.Metric {
						for _, label := range m.Label {
							if label.GetName() == "class" {
								out[label.GetValue()] = m.GetGauge().GetValue()
							}
						}
					}
				}
				return out
			}
			holder := pool.Enter()
			defer holder.Release()
			req, e := http.NewRequest("POST", h.server.URL+"/v1/realtime/calls?model="+routeSlug, strings.NewReader("v=0\r\n"))
			if e != nil {
				t.Fatal(e)
			}
			req.Header.Set("Authorization", "Bearer "+fullKey)
			req.Header.Set("Content-Type", "application/sdp")
			if test.header != "" {
				req.Header.Set("X-OLP-Routing", test.header)
			}
			_, resolved, controlErr := routingControls(req, authority.Policy)
			if controlErr != nil || resolved != test.expected {
				t.Fatalf("fixture priority=%s err=%v", resolved, controlErr)
			}
			done := make(chan error, 1)
			go func() {
				r, e := h.server.Client().Do(req)
				if e == nil {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()
				}
				done <- e
			}()
			var observed map[string]float64
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				observed = depth()
				if observed["normal"]+observed["critical"] > 0 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			holder.Release()
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			t.Logf("priority=%s queued depths=%v", test.expected, observed)
			if pool.Admitted() != 0 {
				t.Fatalf("admission permit leaked: %d", pool.Admitted())
			}
			h.mock.mu.Lock()
			calls := len(h.mock.calls)
			h.mock.mu.Unlock()
			if calls != 0 {
				t.Fatal("unexpected provider dispatch")
			}
			if observed[test.expected] != 1 {
				t.Fatalf("request entered wrong admission class: %v", observed)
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

func TestCompletedRequestMetricsIncludeFallbackAndRefusals(t *testing.T) {
	t.Parallel()
	metrics := telemetry.NewBusinessMetrics(1000, []string{"key"})
	h := newHarness(t, Config{}, Options{Business: metrics})
	h.chat(fullKey, nil)
	h.mock.set("a", failingProvider)
	h.chat(fullKey, nil)
	h.chat("invalid", nil)
	envs := h.sink.await(t, 3)
	registry := prometheus.NewRegistry()
	registry.MustRegister(metrics)
	want := fmt.Sprintf(`
# HELP olp_requests_total Completed gateway requests.
# TYPE olp_requests_total counter
olp_requests_total{error_kind="",key="%s",operation="generation",route="%s",status_class="2xx"} 2
olp_requests_total{error_kind="auth",key="",operation="generation",route="",status_class="4xx"} 1
# HELP olp_attempts_total Upstream attempts.
# TYPE olp_attempts_total counter
olp_attempts_total{key="%s",outcome_class="success",provider_kind="openai_compatible",route="%s",upstream_status_class="2xx"} 2
olp_attempts_total{key="%s",outcome_class="upstream_server",provider_kind="openai_compatible",route="%s",upstream_status_class="5xx"} 1
`, h.keyID, routeSlug, h.keyID, routeSlug, h.keyID, routeSlug)
	if err := testutil.GatherAndCompare(registry, strings.NewReader(want), "olp_requests_total", "olp_attempts_total"); err != nil {
		t.Fatal(err)
	}

	families := gatherBusiness(t, metrics)
	success := businessSample(t, families, "olp_request_duration_seconds", prometheus.Labels{"route": routeSlug, "outcome": "success"}).GetHistogram()
	failure := businessSample(t, families, "olp_request_duration_seconds", prometheus.Labels{"route": "", "outcome": "error"}).GetHistogram()
	attempts := func(class string) *dto.Histogram {
		return businessSample(t, families, "olp_attempt_duration_seconds", prometheus.Labels{"route": routeSlug, "provider_kind": "openai_compatible", "outcome_class": class}).GetHistogram()
	}
	ok, failed := attempts(ClassSuccess), attempts(ClassUpstreamServer)
	overhead := businessSample(t, families, "olp_gateway_overhead_seconds", prometheus.Labels{"route": routeSlug}).GetHistogram()
	if success.GetSampleCount() != 2 || failure.GetSampleCount() != 1 || ok.GetSampleCount() != 2 || failed.GetSampleCount() != 1 || overhead.GetSampleCount() != 2 {
		t.Fatalf("duration counts request=%d/%d attempt=%d/%d overhead=%d", success.GetSampleCount(), failure.GetSampleCount(), ok.GetSampleCount(), failed.GetSampleCount(), overhead.GetSampleCount())
	}
	var total time.Duration
	for _, env := range envs {
		if env.Route == routeSlug {
			total += env.Duration
		}
	}
	if diff := math.Abs(total.Seconds() - overhead.GetSampleSum() - ok.GetSampleSum() - failed.GetSampleSum()); diff > time.Nanosecond.Seconds() {
		t.Fatalf("request duration and its components differ by %gs", diff)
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

func TestConcurrentTerminalPathsRecordOneOutcome(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request.Header.Set("X-Request-Id", "caller-reference")
	x := h.gateway.Entry.SessionCall(httptest.NewRecorder(), request, wire.Chat, "streaming")
	var endings sync.WaitGroup
	for range 8 {
		endings.Go(func() { h.gateway.Settle.Finish(x, &Outcome{Cancelled: true, Committed: true}, http.StatusOK) })
	}
	endings.Wait()
	h.gateway.Settle.Finish(x, &Outcome{}, http.StatusOK)
	got := h.sink.await(t, 1)
	if len(got) != 1 || got[0].Outcome != "cancelled" || !got[0].Committed || got[0].Status != 0 || got[0].RequestID != "caller-reference" || got[0].AccountingID == "" || got[0].AccountingID == got[0].RequestID {
		t.Fatalf("terminal accounting lost commitment or recorded a second outcome: %+v", got)
	}
}
