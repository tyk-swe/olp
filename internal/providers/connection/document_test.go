package connection

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

type identity = config.Identity[*string]
type providerOptions = config.Options[*string]

func openAI(options Options) Configuration {
	return Configuration{
		Identity: identity{Kind: "openai", AuthMode: connectors.AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision},
		Options:  options,
	}
}

type installedPlugin []byte

func (installed installedPlugin) Profile(_ context.Context, digest, profileID string) (*connectors.PluginProfile, error) {
	return connectors.DecodePluginProfile(digest, installed, profileID)
}

func prepare(t *testing.T, c Configuration) (Prepared, error) {
	t.Helper()
	return Prepare(t.Context(), Policy{Egress: &egress.Policy{Strict: true}, Plugins: installedPlugin(testdata(t, "installed-plugin.json"))}, c)
}

func TestPrepareCompletesAUsableConnection(t *testing.T) {
	prepared, err := prepare(t, Configuration{
		Identity: identity{Kind: "openai", AuthMode: connectors.AuthHeaders, ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision},
		Options: Options{
			Options:    providerOptions{CredentialHeaders: []string{" x-tenant-key "}},
			Limits:     &routing.Limits{RequestsPerMinute: new(int64(60)), Supply: routing.Supply{PriorityShares: &routing.Shares{Critical: 40, High: 30, Normal: 20, Low: 10}, SaturationPercent: new(int64(80))}},
			Commitment: &routing.Commitment{Amount: "250.00", Period: "month"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	saved := prepared.Document()
	if want := transport.Endpoints().DefaultEndpoint("openai", "", ""); saved.Endpoint == nil || *saved.Endpoint != want || want == "" {
		t.Fatalf("endpoint %v, want the connector's default %q", saved.Endpoint, want)
	}
	if want := vendors.DefaultFor("openai"); saved.Options.VendorID == nil || *saved.Options.VendorID != want {
		t.Fatalf("vendor %v, want the connector's default %q", saved.Options.VendorID, want)
	}
	if !slices.Equal(saved.Options.CredentialHeaders, []string{"X-Tenant-Key"}) {
		t.Fatalf("credential headers %q, want the canonical name", saved.Options.CredentialHeaders)
	}
}

func storedInputs() map[string]Configuration {
	effective := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ends := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	return map[string]Configuration{
		"null-rich-openai": openAI(Options{}),
		"limits-supply": {Identity: identity{Kind: connectors.KindAnthropic, AuthMode: connectors.AuthAPIKey, ProfileID: "anthropic-messages", ProfileRevision: connectors.ProfileRevision}, Options: Options{Limits: &routing.Limits{
			MaxConcurrency: new(int64(4)), RequestsPerMinute: new(int64(60)), TokensPerMinute: new(int64(100000)),
			Supply: routing.Supply{DailyCostLimit: new("10.00"), MonthlyCostLimit: new("200"), PriorityShares: &routing.Shares{Critical: 40, High: 30, Normal: 20, Low: 10}, SaturationPercent: new(int64(80))},
		}}},
		"commitment": {Identity: identity{Kind: connectors.KindBedrock, AuthMode: "default_chain", ProfileID: "bedrock-converse", ProfileRevision: connectors.ProfileRevision, CloudRegion: new("us-east-1")},
			Options: Options{Commitment: &routing.Commitment{ID: "commitment-1", EffectiveAt: &effective, EndsAt: &ends, Amount: " 1200.50 ", Period: "month"}}},
		"health-probe": {Identity: identity{Kind: connectors.KindGemini, AuthMode: connectors.AuthAPIKey, ProfileID: "gemini-generation", ProfileRevision: connectors.ProfileRevision},
			Options: Options{Options: providerOptions{Models: map[string]json.RawMessage{"gemini-2.5-flash": json.RawMessage(`{"context_length":1048576}`)}}, HealthProbe: &routing.HealthProbe{IntervalSeconds: 300}}},
		"azure-deployment": {Identity: identity{Kind: connectors.KindAzureOpenAI, AuthMode: connectors.AuthAPIKey, ProfileID: "azure-legacy-chat", ProfileRevision: connectors.ProfileRevision,
			Endpoint: new("https://example.openai.azure.com"), Deployment: new("chat-deployment"), APIVersion: new("2024-10-21")},
			Options: Options{
				Options: providerOptions{
					Network:           &egress.ConnectionOptions{CredentialID: "6f1c2d3e-4b5a-4c6d-8e7f-9a0b1c2d3e4f", ConnectTimeoutMS: new(int64(2000)), MaxConnsPerHost: new(8)},
					SemanticHeaders:   map[string]string{"OpenAI-Beta": "assistants=v2"},
					QuerySettings:     map[string]string{"api-version": "2024-10-21"},
					OperationDefaults: map[string]connectors.DefaultSet{"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{"temperature": json.RawMessage(`0.2`)}}},
					Bindings:          map[string]connectors.Binding{"gpt-4o": {Deployment: "gpt-4o-deployment", PrincipalID: "principal-1", Snapshot: "2024-08-06", ResourceScope: "scope-1"}},
					Models:            map[string]json.RawMessage{"gpt-4o": json.RawMessage(`{"context_length":128000}`)},
				},
			}},
		"vertex-batch": {Identity: identity{Kind: connectors.KindVertexAI, AuthMode: "service_account", ProfileID: "vertex-batch-prediction", ProfileRevision: connectors.ProfileRevision,
			CloudRegion: new("us-central1"), CloudProject: new("acme-project"), BatchStorage: &connectors.BatchStorage{InputURIPrefix: "gs://acme-batch/in/", OutputURIPrefix: "gs://acme-batch/out/"}},
			Options: Options{
				Options: providerOptions{
					TuningDatasetURIPrefixes: []string{"gs://acme-tuning/datasets/"},
					DocumentURIPrefixes:      []string{"gs://acme-docs/"},
					QuerySettings:            map[string]string{"$xgafv": "2"},
					Bindings:                 map[string]connectors.Binding{"gemini-2.5-pro": {Region: "us-central1"}},
				},
			}},
		"credential-headers": {Identity: identity{CredentialSource: "caller", Kind: connectors.KindOpenAICompatible, AuthMode: connectors.AuthHeaders, ProfileID: "compatible-chat", ProfileRevision: connectors.ProfileRevision, Endpoint: new("https://llm.example.com/v1")},
			Options: Options{Options: providerOptions{VendorID: new("groq"), CredentialHeaders: []string{"x-tenant-key"}}}},
	}
}

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func golden(t *testing.T, name string) []byte {
	t.Helper()
	return testdata(t, "configuration-"+name+".golden.json")
}

func storedBytes(t *testing.T, c any) string {
	t.Helper()
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

func TestPrepareStoresTheGoldenBytes(t *testing.T) {
	t.Parallel()
	for name, input := range storedInputs() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prepared, err := prepare(t, input)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := storedBytes(t, prepared), string(golden(t, name)); got != want {
				t.Fatalf("stored\n%s\nwant\n%s", got, want)
			}
		})
	}
}
