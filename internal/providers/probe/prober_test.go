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

func TestEphemeralTargetClientAndProbe(t *testing.T) {
	t.Parallel()

	t.Run("probes upstream with empty provider ID", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" {
				http.NotFound(w, r)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer sk-ephemeral" {
				w.WriteHeader(http.StatusUnauthorized)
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
			t.Fatalf("ListModelFacts() error = %v", Classify(err))
		}
		want := []listedModel{{Name: "gpt-4o-mini", Display: "gpt-4o-mini"}}
		if got := listedModels(models); !slices.Equal(got, want) {
			t.Fatalf("listed %+v, want %+v", got, want)
		}
	})

	t.Run("rejects empty provider ID when network credential ID is set", func(t *testing.T) {
		t.Parallel()
		stored, err := json.Marshal(connection.Configuration{
			Identity: config.Identity[*string]{
				Kind:            connectors.KindOpenAICompatible,
				AuthMode:        connectors.AuthAPIKey,
				ProfileID:       "compatible-chat",
				ProfileRevision: connectors.ProfileRevision,
				Endpoint:        new("https://api.example.com/v1"),
			},
			Options: connection.Options{
				Network: &egress.ConnectionOptions{CredentialID: "018f1f77-9823-7b8a-b847-3658e91e4d03"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := connection.Load(stored, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prober(loopback).Client(t.Context(), Target{Connection: prepared, Credential: []byte("sk-test")}); err == nil {
			t.Fatal("Client() error = nil, want error for empty ProviderID with network credential")
		}
	})

	t.Run("enforces egress policy on ephemeral targets", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"}]}`))
		}))
		t.Cleanup(upstream.Close)

		target := upstreamConnection(t, connectors.KindOpenAICompatible, upstream.URL)
		target.ProviderID = ""

		_, err := prober(egress.Policy{Strict: true}).ListModelFacts(t.Context(), target)
		if err == nil {
			t.Fatal("ListModelFacts() error = nil, want egress policy failure")
		}
		if got := Classify(err).Reason; got != InvalidEndpoint {
			t.Fatalf("Classify(err).Reason = %q, want %q", got, InvalidEndpoint)
		}
	})
}
