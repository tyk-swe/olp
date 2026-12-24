package catalog

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func BenchmarkDescribe(b *testing.B) {
	credID := uuid.NewString()
	version := 1
	now := time.Unix(1700000000, 0)
	const (
		targetsPerRoute = 6
		capsPerProvider = 60
	)
	rawMeta := json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text","image"],"output_modalities":["text"],"supported_parameters":["temperature","top_p","max_tokens","tools","tool_choice","response_format","seed","stop","frequency_penalty","presence_penalty","logprobs","top_logprobs"],"data_collection":false,"zero_data_retention":true,"region":"us-east"}`)

	providers := make(map[string]routing.Provider, targetsPerRoute)
	targets := make([]routing.Target, 0, targetsPerRoute)
	prices := make([]rates.RoutingPrice, 0, targetsPerRoute)
	targetModel := fmt.Sprintf("model-%04d", capsPerProvider-1)

	for pIdx := range targetsPerRoute {
		pid := uuid.NewString()
		caps := make([]routing.Capability, 0, capsPerProvider*3)
		models := make(map[string]json.RawMessage, capsPerProvider)
		for cIdx := range capsPerProvider {
			model := fmt.Sprintf("model-%04d", cIdx)
			caps = append(caps,
				routing.Capability{Model: model, Operation: "generation", Surface: "openai", Mode: "unary", ToolCalls: true},
				routing.Capability{Model: model, Operation: "generation", Surface: "anthropic", Mode: "unary", ToolCalls: true},
				routing.Capability{Model: model, Operation: "generation", Surface: "gemini", Mode: "unary", ToolCalls: true},
			)
			models[model] = rawMeta
		}
		providers[pid] = routing.Provider{
			ID:               pid,
			Name:             fmt.Sprintf("provider-%d", pIdx),
			Enabled:          true,
			RevisionID:       uuid.NewString(),
			ActiveCredential: &credID,
			Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
			Options:          config.Options[string]{VendorID: "openai", Models: models},
			Capabilities:     caps,
			Slots: []routing.Slot{{
				ID:                uuid.NewString(),
				Name:              "default",
				Enabled:           true,
				Weight:            1,
				CredentialID:      &credID,
				CredentialVersion: &version,
			}},
		}
		tid := uuid.NewString()
		targets = append(targets, routing.Target{
			ID:            tid,
			RoutingID:     tid,
			ProviderID:    pid,
			ProviderModel: targetModel,
			Weight:        1,
			Timeout:       2000,
		})
		inputRate := fmt.Sprintf("%d.50", pIdx+1)
		outputRate := fmt.Sprintf("%d.00", (pIdx+1)*2)
		prices = append(prices, *rates.NewRoutingPrice(rates.RoutingPrice{
			Price: rates.Price{
				ProviderID:   &pid,
				ProviderKind: "openai",
				VendorID:     new("openai"),
				Model:        targetModel,
				Operation:    "generation",
				Currency:     "USD",
				TokenRates:   rates.TokenRates{InputPerMillion: &inputRate, OutputPerMillion: &outputRate},
			},
			EffectiveAt: now.Add(-time.Hour),
		}))
	}

	routeID := uuid.NewString()
	route := routing.Route{
		ID:             routeID,
		Slug:           "catalog-route",
		RoutingID:      routeID,
		RevisionID:     uuid.NewString(),
		Revision:       1,
		PublishedAt:    now,
		Operations:     []string{"generation"},
		OverallTimeout: 5000,
		MaxAttempts:    targetsPerRoute,
		Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
		Targets:        targets,
	}
	snapshot := routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  providers,
		Routes:     map[string]routing.Route{route.Slug: route},
	}
	view, err := snapshot.CompiledView()
	if err != nil {
		b.Fatal(err)
	}
	inputs := signals.New(signals.Data{RefreshedAt: now, Prices: prices})
	compiledRoute := view.Route(route.Slug)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m := Describe(view, compiledRoute, inputs, "https://gateway.example.test", true, true, now)
		if m.ID != "catalog-route" || len(m.Samples) == 0 || len(m.Prices) == 0 {
			b.Fatalf("unexpected model: %+v", m)
		}
	}
}
