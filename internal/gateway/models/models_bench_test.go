package models

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/routing"
)

func BenchmarkGeminiSupports(b *testing.B) {
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	const capCount = 200
	caps := make([]routing.Capability, 0, capCount)
	for i := range capCount {
		caps = append(caps, routing.Capability{
			Model:     fmt.Sprintf("gemini-%04d", i),
			Operation: "generation",
			Surface:   "gemini",
			Mode:      "unary",
		})
	}
	targetModel := fmt.Sprintf("gemini-%04d", capCount-1)
	models := make(map[string]json.RawMessage, 20)
	for i := range 20 {
		models[fmt.Sprintf("gemini-%04d", i)] = json.RawMessage(`{"context_length":1000000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"]}`)
	}
	models[targetModel] = json.RawMessage(`{"context_length":1000000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"]}`)

	snapshot := routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers: map[string]routing.Provider{
			providerID: {
				ID:               providerID,
				Name:             "bench-gemini",
				Enabled:          true,
				RevisionID:       uuid.NewString(),
				ActiveCredential: &credID,
				Identity:         config.Identity[string]{Kind: "gemini", ProfileID: "gemini-generation", ProfileRevision: "1"},
				Options:          config.Options[string]{VendorID: "google", Models: models},
				Capabilities:     caps,
				Slots: []routing.Slot{{
					ID:                uuid.NewString(),
					Name:              "default",
					Enabled:           true,
					Weight:            1,
					CredentialID:      &credID,
					CredentialVersion: &version,
				}},
			},
		},
		Routes: map[string]routing.Route{
			"bench-gemini": {
				ID:             routeID,
				Slug:           "bench-gemini",
				RoutingID:      routeID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     []string{"generation"},
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{
					ID:            targetID,
					RoutingID:     targetID,
					ProviderID:    providerID,
					ProviderModel: targetModel,
					Weight:        1,
					Timeout:       1000,
				}},
			},
		},
	}
	view, err := snapshot.CompiledView()
	if err != nil {
		b.Fatal(err)
	}
	route := view.Route("bench-gemini")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !geminiSupports(view, route, "generation", "unary") {
			b.Fatal("expected gemini support")
		}
	}
}
