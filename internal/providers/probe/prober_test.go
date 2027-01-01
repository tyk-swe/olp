package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/providers/connection"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

var loopback = egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}

func prober(policy egress.Policy) *Prober {
	return New(&policy, func(string) string { return "" }, nil, nil)
}

func upstreamConnection(t *testing.T, kind connectors.Kind, endpoint string) Target {
	t.Helper()
	profiles := map[connectors.Kind]string{
		connectors.KindOpenAI:           "openai-chat",
		connectors.KindOpenAICompatible: "compatible-chat",
		connectors.KindAnthropic:        "anthropic-messages",
		connectors.KindGemini:           "gemini-generation",
	}
	stored, err := json.Marshal(connection.Configuration{Identity: config.Identity[*string]{
		Kind: kind, AuthMode: connectors.AuthAPIKey, ProfileID: profiles[kind], ProfileRevision: connectors.ProfileRevision, Endpoint: new(endpoint),
	}})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := connection.Load(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Target{ProviderID: "provider-fixture", Connection: prepared, Credential: []byte("sk-test")}
}

type listedModel struct{ Name, Display string }

func listedModels(models []DiscoveredModel) []listedModel {
	listed := make([]listedModel, len(models))
	for i, model := range models {
		listed[i] = listedModel{Name: model.Name, Display: model.Display}
	}
	return listed
}

func TestModelDiscoveryFollowsPagesToTheEnd(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		kind      connectors.Kind
		parameter string
		pages     map[string]string
		want      []listedModel
	}{
		"anthropic has_more and last_id": {connectors.KindAnthropic, "after_id", map[string]string{
			"":         `{"data":[{"id":"claude-a","display_name":"Claude A"},{"id":"claude-b"}],"has_more":true,"last_id":"claude-b"}`,
			"claude-b": `{"data":[{"id":"claude-b"},{"id":"claude-c","display_name":"Claude C"}],"has_more":false,"last_id":"claude-c"}`,
		}, []listedModel{{Name: "claude-a", Display: "Claude A"}, {Name: "claude-b", Display: "claude-b"}, {Name: "claude-c", Display: "Claude C"}}},
		"gemini nextPageToken": {connectors.KindGemini, "pageToken", map[string]string{
			"":       `{"models":[{"name":"models/gemini-a","displayName":"Gemini A"}],"nextPageToken":"page-2"}`,
			"page-2": `{"models":[{"name":"models/gemini-b","displayName":"Gemini B"}]}`,
		}, []listedModel{{Name: "gemini-a", Display: "Gemini A"}, {Name: "gemini-b", Display: "Gemini B"}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, ok := c.pages[r.URL.Query().Get(c.parameter)]
				if !ok || r.URL.Path != "/models" {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(page))
			}))
			t.Cleanup(upstream.Close)
			connection := upstreamConnection(t, c.kind, upstream.URL)
			models, err := prober(loopback).ListModelFacts(t.Context(), connection)
			if err != nil {
				t.Fatal(Classify(err))
			}
			if got := listedModels(models); !slices.Equal(got, c.want) {
				t.Fatalf("listed %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestEphemeralTargetClientAndDiscovery(t *testing.T) {
	t.Parallel()

	t.Run("lists models without ProviderID", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer sk-ephemeral" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"}]}`))
		}))
		t.Cleanup(upstream.Close)

		target := upstreamConnection(t, connectors.KindOpenAICompatible, upstream.URL)
		target.ProviderID = ""
		target.Credential = []byte("sk-ephemeral")

		models, err := prober(loopback).ListModelFacts(t.Context(), target)
		if err != nil {
			t.Fatalf("ListModelFacts() error = %v", err)
		}
		if got, want := listedModels(models), []listedModel{{Name: "gpt-4o-mini", Display: "gpt-4o-mini"}}; !slices.Equal(got, want) {
			t.Fatalf("listed %+v, want %+v", got, want)
		}
	})

	t.Run("rejects empty ProviderID when stored network credential is referenced", func(t *testing.T) {
		t.Parallel()
		stored, err := json.Marshal(connection.Configuration{
			Identity: config.Identity[*string]{
				Kind:            connectors.KindOpenAICompatible,
				AuthMode:        connectors.AuthAPIKey,
				ProfileID:       "compatible-chat",
				ProfileRevision: connectors.ProfileRevision,
				Endpoint:        new("https://example.test/v1"),
			},
			Options: connection.Options{
				Network: &egress.ConnectionOptions{CredentialID: "11111111-1111-1111-1111-111111111111"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := connection.Load(stored, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = prober(loopback).Client(t.Context(), Target{Connection: prepared, Credential: []byte("sk-test")})
		if err == nil {
			t.Fatal("Client() error = nil, want provider identity error")
		}
	})

	t.Run("enforces egress policy on ephemeral targets", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":[{"id":"should-not-reach"}]}`))
		}))
		t.Cleanup(upstream.Close)

		target := upstreamConnection(t, connectors.KindOpenAICompatible, upstream.URL)
		target.ProviderID = ""

		_, err := prober(egress.Policy{Strict: true}).ListModelFacts(t.Context(), target)
		failure, ok := errors.AsType[*Failure](err)
		if !ok || failure.Reason != InvalidEndpoint {
			t.Fatalf("ListModelFacts() err = %#v, want InvalidEndpoint failure", err)
		}
	})
}

func bedrockProbeTarget(t *testing.T, endpoint string) Target {
	t.Helper()
	stored, err := json.Marshal(connection.Configuration{Identity: config.Identity[*string]{
		Kind: connectors.KindBedrock, AuthMode: connectors.AuthStatic, ProfileID: "bedrock-converse",
		ProfileRevision: connectors.ProfileRevision, Endpoint: new(endpoint), CloudRegion: new("us-east-1"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := connection.Load(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Target{
		ProviderID: "bedrock-fixture",
		Connection: prepared,
		Credential: []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456"}`),
	}
}

func TestStatusErrorBedrockHeaders(t *testing.T) {
	t.Parallel()
	target := bedrockProbeTarget(t, "http://127.0.0.1:8080")

	for _, tc := range []struct {
		name       string
		status     int
		headers    http.Header
		body       string
		wantReason Reason
	}{
		{
			name:       "ThrottlingException on 400 maps to UpstreamRateLimit",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}},
			body:       `{"message":"Rate exceeded for secret-value"}`,
			wantReason: UpstreamRateLimit,
		},
		{
			name:       "AccessDeniedException on 400 maps to UpstreamAuthenticationFailed",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			body:       `{"Message":"Access denied for secret-value"}`,
			wantReason: UpstreamAuthenticationFailed,
		},
		{
			name:       "AccessDeniedException on 403 maps to UpstreamPermissionDenied",
			status:     http.StatusForbidden,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException:http://internal.amazon.com/coral/"}},
			body:       `{"Message":"Forbidden for secret-value"}`,
			wantReason: UpstreamPermissionDenied,
		},
		{
			name:       "ValidationException on 400 stays UpstreamRejected",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"ValidationException"}},
			body:       `{"message":"Bad request for secret-value"}`,
			wantReason: UpstreamRejected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failure := statusError(target, tc.status, tc.headers, []byte(tc.body))
			if failure.Reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q (detail=%q)", failure.Reason, tc.wantReason, failure.Detail)
			}
			if strings.Contains(failure.Detail, "secret-value") {
				t.Fatalf("raw upstream text leaked in Failure.Detail: %q", failure.Detail)
			}
		})
	}
}

func TestProberPreservesHeadersOnHTTPAndWebSocketRejections(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Amzn-Errortype", "com.amazonaws.bedrock#ThrottlingException")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"Throttled upstream"}`)
	}))
	t.Cleanup(srv.Close)

	p := prober(loopback)
	target := bedrockProbeTarget(t, srv.URL)

	t.Run("Prober.call preserves headers via ListModelFacts", func(t *testing.T) {
		t.Parallel()
		_, err := p.ListModelFacts(t.Context(), target)
		failure := Classify(err)
		if failure.Reason != UpstreamRateLimit {
			t.Fatalf("reason = %q, want %q (detail=%q)", failure.Reason, UpstreamRateLimit, failure.Detail)
		}
	})

	t.Run("doProbeHTTP preserves headers", func(t *testing.T) {
		t.Parallel()
		client, err := p.Client(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.doProbeHTTP(t.Context(), target, client, http.MethodGet, srv.URL+"/probe", nil, nil)
		failure := Classify(err)
		if failure.Reason != UpstreamRateLimit {
			t.Fatalf("reason = %q, want %q (detail=%q)", failure.Reason, UpstreamRateLimit, failure.Detail)
		}
	})

	t.Run("dialProbeWebSocket preserves headers", func(t *testing.T) {
		t.Parallel()
		client, err := p.Client(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
		_, err = p.dialProbeWebSocket(t.Context(), target, wsURL, client)
		failure := Classify(err)
		if failure.Reason != UpstreamRateLimit {
			t.Fatalf("reason = %q, want %q (detail=%q)", failure.Reason, UpstreamRateLimit, failure.Detail)
		}
	})
}

func TestReadBedrockProbeStreamInvocationMetrics(t *testing.T) {
	t.Parallel()
	encodeChunk := func(nativeJSON string) []byte {
		t.Helper()
		payload, err := json.Marshal(map[string][]byte{"bytes": []byte(nativeJSON)})
		if err != nil {
			t.Fatalf("marshal chunk: %v", err)
		}
		msg := eventstream.Message{Payload: payload}
		msg.Headers.Set(":message-type", eventstream.StringValue("event"))
		msg.Headers.Set(":event-type", eventstream.StringValue("chunk"))
		var buf bytes.Buffer
		if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
			t.Fatalf("encode chunk: %v", err)
		}
		return buf.Bytes()
	}

	t.Run("accepts chunk carrying amazon-bedrock-invocationMetrics", func(t *testing.T) {
		t.Parallel()
		stream := bytes.Join([][]byte{
			encodeChunk(`{"generation":"OK","stop_reason":null}`),
			encodeChunk(`{"generation":"","stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":5,"outputTokenCount":2}}`),
		}, nil)
		if err := readBedrockProbeStream(stream, bodyLimit, false); err != nil {
			t.Fatalf("readBedrockProbeStream returned error: %v", err)
		}
	})

	t.Run("Claude certification requires message_stop despite invocationMetrics", func(t *testing.T) {
		t.Parallel()
		metrics := encodeChunk(`{"type":"content_block_delta","amazon-bedrock-invocationMetrics":{"inputTokenCount":5,"outputTokenCount":2}}`)
		certify := func(stream []byte) error {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(stream)
			}))
			defer upstream.Close()
			tuple := connection.Capability{Operation: "bedrock_invoke", Surface: "bedrock", Mode: "streaming"}
			return prober(loopback).certifyBedrockIngress(t.Context(), bedrockProbeTarget(t, upstream.URL), "anthropic.claude-3-5-sonnet-20241022-v2:0", tuple)
		}
		err := certify(metrics)
		if failure, ok := errors.AsType[*Failure](err); !ok || failure.Reason != ProviderProtocolError {
			t.Fatalf("metrics without message_stop: err = %v, want ProviderProtocolError", err)
		}
		if err := certify(bytes.Join([][]byte{metrics, encodeChunk(`{"type":"message_stop"}`)}, nil)); err != nil {
			t.Fatalf("metrics with message_stop: %v", err)
		}
	})

	t.Run("rejects stream without terminal event", func(t *testing.T) {
		t.Parallel()
		stream := encodeChunk(`{"generation":"OK","stop_reason":null}`)
		if err := readBedrockProbeStream(stream, bodyLimit, false); err == nil {
			t.Fatal("expected error when probe stream lacks terminal event")
		}
	})
}

func anthropicProbeTargetWithBeta(t *testing.T, endpoint, beta string) Target {
	t.Helper()
	cfg := connection.Configuration{
		Identity: config.Identity[*string]{
			Kind:            connectors.KindAnthropic,
			AuthMode:        connectors.AuthAPIKey,
			ProfileID:       "anthropic-messages",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        new(endpoint),
		},
		Options: connection.Options{
			SemanticHeaders: map[string]string{"Anthropic-Beta": beta},
		},
	}
	stored, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := connection.Load(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Target{ProviderID: "anthropic-fixture", Connection: prepared, Credential: []byte("sk-ant-test")}
}

func TestAnthropicProbeMergesSemanticBetaHeader(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		semanticBeta   string
		wantMergedBeta string
		wantBatchBeta  string
	}{
		{
			name:           "custom provider beta merges with probe files beta",
			semanticBeta:   "prompt-caching-2024-07-31",
			wantMergedBeta: "prompt-caching-2024-07-31,files-api-2025-04-14",
			wantBatchBeta:  "prompt-caching-2024-07-31",
		},
		{
			name:           "duplicate files beta token is deduplicated in order",
			semanticBeta:   "prompt-caching-2024-07-31, files-api-2025-04-14, token-efficient-tools-2025-02-19",
			wantMergedBeta: "prompt-caching-2024-07-31,files-api-2025-04-14,token-efficient-tools-2025-02-19",
			wantBatchBeta:  "prompt-caching-2024-07-31, files-api-2025-04-14, token-efficient-tools-2025-02-19",
		},
		{
			name:           "whitespace-padded list drops empty tokens and trims entries",
			semanticBeta:   "  prompt-caching-2024-07-31 , , token-efficient-tools-2025-02-19  ",
			wantMergedBeta: "prompt-caching-2024-07-31,token-efficient-tools-2025-02-19,files-api-2025-04-14",
			wantBatchBeta:  "prompt-caching-2024-07-31 , , token-efficient-tools-2025-02-19",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var filesBeta, batchesBeta, skillsBeta string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/files":
					filesBeta = strings.Join(r.Header.Values("Anthropic-Beta"), ",")
					_, _ = w.Write([]byte(`{"data":[]}`))
				case "/messages/batches":
					batchesBeta = strings.Join(r.Header.Values("Anthropic-Beta"), ",")
					_, _ = w.Write([]byte(`{"data":[]}`))
				case "/skills":
					skillsBeta = strings.Join(r.Header.Values("Anthropic-Beta"), ",")
					_, _ = w.Write([]byte(`{"data":[{"id":"skill_1"}]}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(upstream.Close)

			p := prober(loopback)
			target := anthropicProbeTargetWithBeta(t, upstream.URL, tc.semanticBeta)

			batchTuple := connection.Capability{Operation: "batch", Surface: "anthropic", Mode: "unary"}
			if err := p.ValidateCapability(t.Context(), target, "claude-sonnet-4-5", batchTuple); err != nil {
				t.Fatalf("ValidateCapability(batch) error = %v", err)
			}
			if filesBeta != tc.wantMergedBeta {
				t.Fatalf("/files Anthropic-Beta = %q, want %q", filesBeta, tc.wantMergedBeta)
			}
			if batchesBeta != tc.wantBatchBeta {
				t.Fatalf("/messages/batches Anthropic-Beta = %q, want %q", batchesBeta, tc.wantBatchBeta)
			}

			skillTuple := connection.Capability{Operation: "skill", Surface: "anthropic", Mode: "unary"}
			if err := p.ValidateCapability(t.Context(), target, "claude-sonnet-4-5", skillTuple); err != nil {
				t.Fatalf("ValidateCapability(skill) error = %v", err)
			}
			if skillsBeta != tc.wantMergedBeta {
				t.Fatalf("/skills Anthropic-Beta = %q, want %q", skillsBeta, tc.wantMergedBeta)
			}
		})
	}
}

func TestMergeAnthropicBetaEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("empty and whitespace-only provider beta values produce clean header without mutating required", func(t *testing.T) {
		t.Parallel()
		for _, providerBeta := range []string{"", "   ", " , , "} {
			required := anthropicFilesBeta()
			dst := http.Header{"Anthropic-Beta": {providerBeta}}
			mergeAnthropicBeta(dst, required)
			if got := dst.Get("Anthropic-Beta"); got != "files-api-2025-04-14" {
				t.Fatalf("providerBeta=%q: got %q, want %q", providerBeta, got, "files-api-2025-04-14")
			}
			if !slices.Equal(required.Values("Anthropic-Beta"), []string{"files-api-2025-04-14"}) {
				t.Fatalf("required header mutated: %v", required)
			}
		}
	})

	t.Run("no-op when required header has no Anthropic-Beta", func(t *testing.T) {
		t.Parallel()
		dst := http.Header{"Anthropic-Beta": {"custom-beta"}}
		required := http.Header{"Accept": {"application/vnd.amazon.eventstream"}}
		mergeAnthropicBeta(dst, required)
		if got := dst.Get("Anthropic-Beta"); got != "custom-beta" {
			t.Fatalf("got %q, want %q", got, "custom-beta")
		}
	})
}

func TestSageMakerAndVendorStatusErrorClassification(t *testing.T) {
	t.Parallel()

	sagemakerStored, err := json.Marshal(connection.Configuration{Identity: config.Identity[*string]{
		Kind:            connectors.KindSageMaker,
		AuthMode:        connectors.AuthStatic,
		ProfileID:       "sagemaker-openai-chat",
		ProfileRevision: connectors.ProfileRevision,
		CloudRegion:     new("us-east-1"),
		Endpoint:        new("https://runtime.sagemaker.us-east-1.amazonaws.com"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	sagemakerPrepared, err := connection.Load(sagemakerStored, nil)
	if err != nil {
		t.Fatal(err)
	}
	sagemakerTarget := Target{ProviderID: "sagemaker-fixture", Connection: sagemakerPrepared}

	for _, tc := range []struct {
		name       string
		status     int
		headers    http.Header
		body       string
		wantReason Reason
	}{
		{
			name:       "sagemaker ThrottlingException maps to UpstreamRateLimit",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"com.amazonaws.sagemaker#ThrottlingException"}},
			body:       `{"message":"Rate exceeded for secret-value"}`,
			wantReason: UpstreamRateLimit,
		},
		{
			name:       "sagemaker AccessDeniedException on 400 maps to UpstreamAuthenticationFailed",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException"}},
			body:       `{"Message":"Denied for secret-value"}`,
			wantReason: UpstreamAuthenticationFailed,
		},
		{
			name:       "sagemaker AccessDeniedException on 403 maps to UpstreamPermissionDenied",
			status:     http.StatusForbidden,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException"}},
			body:       `{"Message":"Forbidden for secret-value"}`,
			wantReason: UpstreamPermissionDenied,
		},
		{
			name:       "sagemaker ValidationError maps to UpstreamRejected",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"ValidationError"}},
			body:       `{"message":"Invalid endpoint for secret-value"}`,
			wantReason: UpstreamRejected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failure := statusError(sagemakerTarget, tc.status, tc.headers, []byte(tc.body))
			if failure.Reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q (detail=%q)", failure.Reason, tc.wantReason, failure.Detail)
			}
			if strings.Contains(failure.Detail, "secret-value") {
				t.Fatalf("raw upstream text leaked in Failure.Detail: %q", failure.Detail)
			}
		})
	}
}

type stubNetworkSecrets struct {
	mu     sync.Mutex
	calls  int
	secret []byte
	err    error
}

func (s *stubNetworkSecrets) NetworkSecret(_ context.Context, _, _ string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.secret, nil
}

func grantPluginTarget(t *testing.T, profileID, endpoint string, netOpts *egress.ConnectionOptions) Target {
	t.Helper()
	stored, err := json.Marshal(connection.Configuration{
		Identity: config.Identity[*string]{
			Kind:            connectors.KindPlugin,
			AuthMode:        connectors.AuthGrant,
			ProfileID:       profileID,
			ProfileRevision: "rev-1",
			Endpoint:        new(endpoint),
		},
		Options: connection.Options{Network: netOpts},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := connection.Load(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Target{ProviderID: "provider-grant-1", Connection: prepared}
}

func testServerTrustRootsPEM(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("test server has no certificate")
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
}

func TestProberClientEmptyCredentialGuardrail(t *testing.T) {
	t.Parallel()

	p := prober(loopback)

	t.Run("rejects nil and empty credential on AuthGrant provider", func(t *testing.T) {
		t.Parallel()
		for _, cred := range [][]byte{nil, {}} {
			target := grantPluginTarget(t, "codex-subscription", "https://example.test/v1", nil)
			target.Credential = cred
			if _, err := p.Client(t.Context(), target); err == nil {
				t.Fatalf("Client(cred=%v) error = nil, want error", cred)
			}
		}
	})

	t.Run("rejects nil and empty credential on credential-bearing provider", func(t *testing.T) {
		t.Parallel()
		for _, cred := range [][]byte{nil, {}} {
			target := upstreamConnection(t, connectors.KindOpenAI, "https://example.test/v1")
			target.Credential = cred
			if _, err := p.Client(t.Context(), target); err == nil {
				t.Fatalf("Client(cred=%v) error = nil, want error", cred)
			}
		}
	})

	t.Run("allows nil credential on AuthNone provider", func(t *testing.T) {
		t.Parallel()
		stored, err := json.Marshal(connection.Configuration{
			Identity: config.Identity[*string]{
				Kind:            connectors.KindOpenAICompatible,
				AuthMode:        connectors.AuthNone,
				ProfileID:       "compatible-chat",
				ProfileRevision: connectors.ProfileRevision,
				Endpoint:        new("http://127.0.0.1:8080/v1"),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := connection.Load(stored, nil)
		if err != nil {
			t.Fatal(err)
		}
		client, err := p.Client(t.Context(), Target{ProviderID: "provider-none", Connection: prepared})
		if err != nil {
			t.Fatalf("Client(AuthNone, nil) error = %v", err)
		}
		if client == nil {
			t.Fatal("Client(AuthNone, nil) returned nil client")
		}
	})

	t.Run("allows nil credential on ambient-identity provider", func(t *testing.T) {
		t.Parallel()
		stored, err := json.Marshal(connection.Configuration{
			Identity: config.Identity[*string]{
				Kind:            connectors.KindBedrock,
				AuthMode:        connectors.AuthDefaultChain,
				ProfileID:       "bedrock-converse",
				ProfileRevision: connectors.ProfileRevision,
				CloudRegion:     new("us-east-1"),
				Endpoint:        new("https://bedrock-runtime.us-east-1.amazonaws.com"),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := connection.Load(stored, nil)
		if err != nil {
			t.Fatal(err)
		}
		client, err := p.Client(t.Context(), Target{ProviderID: "provider-bedrock", Connection: prepared})
		if err != nil {
			t.Fatalf("Client(AuthDefaultChain, nil) error = %v", err)
		}
		if client == nil {
			t.Fatal("Client(AuthDefaultChain, nil) returned nil client")
		}
	})
}

func TestProberEphemeralClientIsolationAndFingerprint(t *testing.T) {
	t.Parallel()

	type observedReq struct {
		remoteAddr string
		proto      string
		didResume  bool
	}

	for _, tc := range []struct {
		name      string
		profileID string
		wantProto string
	}{
		{name: "codex chrome fingerprint", profileID: "codex-subscription", wantProto: "HTTP/2.0"},
		{name: "claude node tls fingerprint", profileID: "claude-subscription", wantProto: "HTTP/1.1"},
		{name: "antigravity default connection client", profileID: "antigravity-subscription", wantProto: "HTTP/2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var seen []observedReq
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, observedReq{
					remoteAddr: r.RemoteAddr,
					proto:      r.Proto,
					didResume:  r.TLS != nil && r.TLS.DidResume,
				})
				mu.Unlock()
				_, _ = io.WriteString(w, "ok")
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)

			netOpts := &egress.ConnectionOptions{TrustRootsPEM: testServerTrustRootsPEM(t, srv)}
			target := grantPluginTarget(t, tc.profileID, srv.URL, netOpts)
			p := prober(loopback)

			// Seed a pooled client for a credential-bearing probe to ensure ephemeral calls cause zero cache churn.
			pooledTarget := target
			pooledTarget.Credential = []byte("existing-slot-credential")
			pooledBefore, err := p.Client(t.Context(), pooledTarget)
			if err != nil {
				t.Fatalf("pooled Client() error = %v", err)
			}

			c1, err := p.EphemeralClient(t.Context(), target, "enrollment-1")
			if err != nil {
				t.Fatalf("EphemeralClient(1) error = %v", err)
			}
			defer c1.CloseIdleConnections()

			c2, err := p.EphemeralClient(t.Context(), target, "enrollment-2")
			if err != nil {
				t.Fatalf("EphemeralClient(2) error = %v", err)
			}
			defer c2.CloseIdleConnections()

			if c1 == c2 {
				t.Fatal("EphemeralClient returned identical *http.Client instances for distinct operations")
			}
			if c1.Transport == c2.Transport {
				t.Fatal("EphemeralClient returned identical RoundTripper instances for distinct operations")
			}

			// Verify pooled client is untouched after ephemeral calls.
			pooledAfter, err := p.Client(t.Context(), pooledTarget)
			if err != nil {
				t.Fatalf("pooled Client() after ephemeral error = %v", err)
			}
			if pooledBefore != pooledAfter {
				t.Fatal("pooled client changed after EphemeralClient calls")
			}

			for i, client := range []*http.Client{c1, c2} {
				resp, err := client.Get(srv.URL + "/oauth/token")
				if err != nil {
					t.Fatalf("client %d GET failed: %v", i+1, err)
				}
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}

			mu.Lock()
			got := slices.Clone(seen)
			mu.Unlock()
			if len(got) != 2 {
				t.Fatalf("observed %d requests, want 2", len(got))
			}
			if got[0].proto != tc.wantProto || got[1].proto != tc.wantProto {
				t.Fatalf("negotiated protocols = (%q, %q), want %q", got[0].proto, got[1].proto, tc.wantProto)
			}
			if got[0].remoteAddr == got[1].remoteAddr {
				t.Fatalf("distinct ephemeral clients reused TCP socket %q", got[0].remoteAddr)
			}
			if got[1].didResume {
				t.Fatal("second ephemeral client resumed a TLS session from the first client")
			}
		})
	}
}

func TestProberEphemeralClientValidationAndSecrets(t *testing.T) {
	t.Parallel()

	t.Run("requires non-empty scope key", func(t *testing.T) {
		t.Parallel()
		p := prober(loopback)
		for _, profileID := range []string{"codex-subscription", "antigravity-subscription"} {
			target := grantPluginTarget(t, profileID, "https://example.test/v1", nil)
			for _, badScope := range []string{"", "   ", " padded "} {
				if _, err := p.EphemeralClient(t.Context(), target, badScope); err == nil {
					t.Fatalf("EphemeralClient(%q, %q) error = nil, want error", profileID, badScope)
				}
			}
		}
	})

	t.Run("resolves stored network secrets and rejects missing ProviderID", func(t *testing.T) {
		t.Parallel()
		store := &stubNetworkSecrets{secret: []byte(`{"proxy_username":"proxy-user","proxy_password":"proxy-password"}`)}
		p := New(&loopback, func(string) string { return "" }, nil, store)
		netOpts := &egress.ConnectionOptions{
			ProxyURL:     "http://127.0.0.1:3128",
			CredentialID: "11111111-1111-1111-1111-111111111111",
		}
		target := grantPluginTarget(t, "codex-subscription", "https://example.test/v1", netOpts)

		client, err := p.EphemeralClient(t.Context(), target, "enrollment-secret-test")
		if err != nil {
			t.Fatalf("EphemeralClient() error = %v", err)
		}
		client.CloseIdleConnections()
		if store.calls != 1 {
			t.Fatalf("NetworkSecret calls = %d, want 1", store.calls)
		}

		target.ProviderID = ""
		if _, err := p.EphemeralClient(t.Context(), target, "enrollment-secret-test"); err == nil {
			t.Fatal("EphemeralClient() with empty ProviderID error = nil, want error")
		}
	})

	t.Run("concurrent ephemeral calls return distinct clients", func(t *testing.T) {
		t.Parallel()
		p := prober(loopback)
		target := grantPluginTarget(t, "codex-subscription", "https://example.test/v1", nil)

		const n = 8
		clients := make([]*http.Client, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				clients[idx], errs[idx] = p.EphemeralClient(t.Context(), target, "concurrent-"+string(rune('a'+idx)))
			}(i)
		}
		wg.Wait()
		for i := range n {
			if errs[i] != nil {
				t.Fatalf("EphemeralClient(%d) error = %v", i, errs[i])
			}
			defer clients[i].CloseIdleConnections()
			for j := i + 1; j < n; j++ {
				if clients[i] == clients[j] || clients[i].Transport == clients[j].Transport {
					t.Fatalf("concurrent ephemeral clients %d and %d shared client/transport", i, j)
				}
			}
		}
	})
}
