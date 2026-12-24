package mcp

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/routing"
)

func BenchmarkWorkflowTargetCanExceedContext(b *testing.B) {
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	const capCount = 200
	caps := make([]routing.Capability, 0, capCount)
	for i := range capCount {
		caps = append(caps, routing.Capability{
			Model:     fmt.Sprintf("model-%04d", i),
			Operation: "generation",
			Surface:   "openai",
			Mode:      "unary",
			ToolCalls: true,
		})
	}
	targetModel := fmt.Sprintf("model-%04d", capCount-1)
	models := make(map[string]json.RawMessage, 20)
	for i := range 20 {
		models[fmt.Sprintf("model-%04d", i)] = json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["temperature","top_p","tools"]}`)
	}
	models[targetModel] = json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["temperature","top_p","tools"]}`)

	snapshot := routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers: map[string]routing.Provider{
			providerID: {
				ID:               providerID,
				Name:             "bench-provider",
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
			},
		},
		Routes: map[string]routing.Route{
			"bench-route": {
				ID:             routeID,
				Slug:           "bench-route",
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
	route := view.Route("bench-route")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !workflowTargetCanExceedContext(view, route, "openai", "unary", nil) {
			b.Fatal("expected context limit support")
		}
	}
}
