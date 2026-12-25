package probe

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"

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

func cloudConnection(t *testing.T, kind connectors.Kind, profileID, endpoint string) Target {
	t.Helper()
	stored, err := json.Marshal(connection.Configuration{Identity: config.Identity[*string]{
		Kind:            kind,
		AuthMode:        connectors.AuthStatic,
		ProfileID:       profileID,
		ProfileRevision: connectors.ProfileRevision,
		Endpoint:        new(endpoint),
		CloudRegion:     new("us-east-1"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := connection.Load(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Target{
		ProviderID: "cloud-fixture",
		Connection: prepared,
		Credential: []byte(`{"access_key_id":"AKIAFIXTUREKEY123456","secret_access_key":"FIXTURESECRETKEY1234567890"}`),
	}
}

func TestStatusErrorUsesResponseHeadersAndRedactsDetail(t *testing.T) {
	t.Parallel()
	bedrock := cloudConnection(t, connectors.KindBedrock, "bedrock-converse", "http://127.0.0.1:8080")
	sagemaker := cloudConnection(t, connectors.KindSageMaker, "sagemaker-openai-chat", "http://127.0.0.1:8080")

	for _, tc := range []struct {
		name       string
		target     Target
		status     int
		headers    http.Header
		body       string
		wantReason Reason
	}{
		{
			name:       "Bedrock ThrottlingException header",
			target:     bedrock,
			status:     http.StatusTooManyRequests,
			headers:    http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}},
			body:       `{"message":"raw upstream secret token"}`,
			wantReason: UpstreamRateLimit,
		},
		{
			name:       "Bedrock AccessDeniedException header",
			target:     bedrock,
			status:     http.StatusForbidden,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			body:       `{"Message":"raw upstream secret token"}`,
			wantReason: UpstreamPermissionDenied,
		},
		{
			name:       "SageMaker 424 ModelError unwraps 429",
			target:     sagemaker,
			status:     http.StatusFailedDependency,
			headers:    http.Header{"X-Amzn-Errortype": {"ModelError"}},
			body:       `{"OriginalStatusCode":429,"OriginalMessage":"raw upstream secret token"}`,
			wantReason: UpstreamRateLimit,
		},
		{
			name:       "SageMaker 424 ModelError unwraps 401",
			target:     sagemaker,
			status:     http.StatusFailedDependency,
			headers:    http.Header{"X-Amzn-Errortype": {"ModelError"}},
			body:       `{"OriginalStatusCode":401,"OriginalMessage":"raw upstream secret token"}`,
			wantReason: UpstreamAuthenticationFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failure := statusError(tc.target, tc.status, tc.headers, []byte(tc.body))
			if failure.Reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q (detail=%q)", failure.Reason, tc.wantReason, failure.Detail)
			}
			if failure.Detail == "" || slices.Contains([]string{tc.body, "raw upstream secret token"}, failure.Detail) {
				t.Fatalf("unexpected failure detail %q", failure.Detail)
			}
		})
	}
}

func TestProbeHTTPAndWebSocketPreserveHeadersAndBody(t *testing.T) {
	t.Parallel()

	t.Run("doProbeHTTP unwraps SageMaker 424 error body and headers", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Amzn-Errortype", "ModelError")
			w.WriteHeader(http.StatusFailedDependency)
			_, _ = w.Write([]byte(`{"OriginalStatusCode":429,"OriginalMessage":"throttled"}`))
		}))
		t.Cleanup(server.Close)

		p := prober(loopback)
		target := cloudConnection(t, connectors.KindSageMaker, "sagemaker-openai-chat", server.URL)
		client, err := p.Client(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.doProbeHTTP(t.Context(), target, client, http.MethodPost, server.URL+"/invocations", []byte(`{}`), nil)
		failure := Classify(err)
		if failure.Reason != UpstreamRateLimit {
			t.Fatalf("reason = %q, want %q", failure.Reason, UpstreamRateLimit)
		}
	})

	t.Run("dialProbeWebSocket unwraps SageMaker 424 error body and headers", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Amzn-Errortype", "ModelError")
			w.WriteHeader(http.StatusFailedDependency)
			_, _ = w.Write([]byte(`{"OriginalStatusCode":403,"OriginalMessage":"denied"}`))
		}))
		t.Cleanup(server.Close)

		p := prober(loopback)
		target := cloudConnection(t, connectors.KindSageMaker, "sagemaker-openai-chat", server.URL)
		client, err := p.Client(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		wsURL := "ws" + server.URL[len("http"):] + "/realtime"
		_, err = p.dialProbeWebSocket(t.Context(), target, wsURL, client)
		failure := Classify(err)
		if failure.Reason != UpstreamPermissionDenied {
			t.Fatalf("reason = %q, want %q", failure.Reason, UpstreamPermissionDenied)
		}
	})
}
