package catalog

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestDescribePrivacyAndSamples(t *testing.T) {
	t.Parallel()

	p := routing.Provider{
		ID:      "p",
		Enabled: true,
		Capabilities: []routing.Capability{
			{Model: "a", Operation: "embeddings", Surface: "openai", Mode: "unary"},
			{Model: "a", Operation: "generation", Surface: "anthropic", Mode: "stream"},
		},
	}
	p.Models = map[string]json.RawMessage{
		"a": []byte(`{"data_collection":false,"zero_data_retention":true,"region":"west"}`),
		"b": []byte(`{"data_collection":true,"zero_data_retention":false,"region":"east"}`),
	}
	view := (&routing.Snapshot{Providers: map[string]routing.Provider{"p": p, "disabled": {ID: "disabled"}}}).ReadOnly()
	describe := func(expose bool, models ...string) Model {
		r := routing.Route{
			Slug:       "public",
			Operations: []string{"embeddings", "generation"},
			Targets:    []routing.Target{{ProviderID: "disabled", ProviderModel: "hidden"}},
		}
		for _, model := range models {
			r.Targets = append(r.Targets, routing.Target{ProviderID: "p", ProviderModel: model})
		}
		return Describe(view, r, nil, "https://example.test/", false, expose, time.Unix(1, 0))
	}
	known := describe(false, "a")
	if !reflect.DeepEqual(known.Privacy, Privacy{new(false), new(true), []string{"west"}, []string{}}) ||
		len(known.UpstreamModels) != 0 {
		t.Errorf("known %+v", known)
	}
	if len(known.Samples) != 1 || known.Samples[0].SDK != "openai" || known.Samples[0].Operation != "embeddings" ||
		!strings.Contains(known.Samples[0].Code, `"public"`) ||
		!strings.Contains(known.Samples[0].Code, "https://example.test/v1") {
		t.Errorf("samples %+v", known.Samples)
	}
	unknown := describe(true, "a", "missing")
	if !reflect.DeepEqual(unknown.Privacy, Privacy{nil, nil, []string{"west"}, []string{"data_collection", "zero_data_retention", "regions"}}) {
		t.Errorf("partial %+v", unknown.Privacy)
	}
	mixed := describe(true, "missing", "b", "a", "b")
	if !reflect.DeepEqual(mixed.Privacy, Privacy{new(true), new(false), []string{"east", "west"}, []string{"regions"}}) ||
		!slices.Equal(mixed.UpstreamModels, []string{"a", "b", "missing"}) {
		t.Errorf("mixed %+v", mixed)
	}
	if empty := describe(true); len(empty.Samples) != 0 || len(empty.Privacy.Unknown) != 3 || len(empty.UpstreamModels) != 0 {
		t.Errorf("disabled %+v", empty)
	}
}

func TestCatalogPriceRanges(t *testing.T) {
	t.Parallel()

	now := time.Unix(123, 0)
	view := (&routing.Snapshot{Providers: map[string]routing.Provider{"p": {ID: "p", Enabled: true}}}).ReadOnly()
	price := func(model, currency, input string, cached *string) rates.RoutingPrice {
		p := rates.Price{Model: model, Operation: "generation", Currency: currency}
		p.InputPerMillion, p.CachedInputPerMillion = new(input), cached
		return rates.RoutingPrice{Price: p}
	}
	inputs := signals.New(signals.Data{
		RefreshedAt: now,
		Prices: []rates.RoutingPrice{
			price("a", "USD", "10.00", new("0.000000000002")),
			price("b", "USD", "2.000000000001", nil),
			price("c", "EUR", "1", nil),
		},
	})
	route := routing.Route{
		Slug:       "chat",
		Operations: []string{"generation"},
		Targets: []routing.Target{
			{ProviderID: "p", ProviderModel: "a"},
			{ProviderID: "p", ProviderModel: "b"},
			{ProviderID: "p", ProviderModel: "unpriced", Shadow: &routing.Shadow{}},
		},
	}
	describe := func(show bool) []Price { return Describe(view, route, inputs, "", show, false, now).Prices }
	if len(describe(false)) != 0 {
		t.Fatal("prices exposed without opt-in")
	}
	if got := describe(true); len(got) != 1 || !got[0].Complete ||
		*got[0].InputPerMillion != (Range{"2.000000000001", "10"}) ||
		*got[0].CachedInputPerMillion != (Range{"0.000000000002", "2.000000000001"}) {
		t.Fatalf("ranges %+v", got)
	}
	route.Targets[2].Shadow = nil
	if got := describe(true); len(got) != 1 || got[0].Complete {
		t.Errorf("missing price %+v", got)
	}
	route.Targets[2].ProviderModel = "c"
	if got := describe(true); len(got) != 2 || got[0].Currency != "EUR" || got[1].Currency != "USD" ||
		got[0].Complete || got[1].Complete {
		t.Errorf("mixed currencies %+v", got)
	}
}

func TestDescribeCompiledViewMatchesEffectiveCapabilities(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	rawMeta := json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text","image"],"output_modalities":["text"],"supported_parameters":["temperature","tools"],"data_collection":false,"zero_data_retention":true,"region":"eu-west"}`)

	snapshot := routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers: map[string]routing.Provider{
			providerID: {
				ID:               providerID,
				Name:             "primary",
				Enabled:          true,
				RevisionID:       uuid.NewString(),
				ActiveCredential: &credID,
				Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
				Options:          config.Options[string]{VendorID: "openai", Models: map[string]json.RawMessage{"gpt-test": rawMeta}},
				Capabilities: []routing.Capability{
					{Model: "gpt-test", Operation: "generation", Surface: "openai", Mode: "unary", ToolCalls: true},
				},
				Slots: []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credID, CredentialVersion: &version}},
			},
		},
		Routes: map[string]routing.Route{
			"public-chat": {
				ID: routeID, Slug: "public-chat", RoutingID: routeID, RevisionID: uuid.NewString(), Revision: 1,
				PublishedAt: now, Operations: []string{"generation"}, OverallTimeout: 5000, MaxAttempts: 1,
				Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets:  []routing.Target{{ID: targetID, RoutingID: targetID, ProviderID: providerID, ProviderModel: "gpt-test", Weight: 1, Timeout: 2000}},
			},
		},
	}
	view, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price: rates.Price{
			ProviderID:   &providerID,
			ProviderKind: "openai",
			VendorID:     new("openai"),
			Model:        "gpt-test",
			Operation:    "generation",
			Currency:     "USD",
			TokenRates:   rates.TokenRates{InputPerMillion: new("3.00"), OutputPerMillion: new("9.00")},
		},
		EffectiveAt: now.Add(-time.Hour),
	})
	inputs := signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{*price}})
	route := view.Route("public-chat")
	got := Describe(view, route, inputs, "https://gateway.example.test", true, true, now)

	wantCaps := routing.EffectiveCapabilities(view, route)
	if !reflect.DeepEqual(got.Capabilities, wantCaps) {
		t.Fatalf("capabilities mismatch: got %+v want %+v", got.Capabilities, wantCaps)
	}
	if !reflect.DeepEqual(got.Privacy, Privacy{new(false), new(true), []string{"eu-west"}, []string{}}) {
		t.Fatalf("privacy mismatch: %+v", got.Privacy)
	}
	if !slices.Equal(got.UpstreamModels, []string{"gpt-test"}) {
		t.Fatalf("upstream models = %v", got.UpstreamModels)
	}
	if len(got.Prices) != 1 || !got.Prices[0].Complete || got.Prices[0].InputPerMillion == nil || got.Prices[0].InputPerMillion.Minimum != "3" {
		t.Fatalf("prices = %+v", got.Prices)
	}
	if len(got.Samples) != 1 || got.Samples[0].SDK != "openai" || got.Samples[0].Operation != "generation" {
		t.Fatalf("samples = %+v", got.Samples)
	}
}
