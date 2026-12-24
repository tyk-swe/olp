package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func benchmarkModelsHandler(b *testing.B, routeCount, targetsPerRoute, capsPerProvider int) *Handler {
	b.Helper()
	credID := uuid.NewString()
	version := 1
	now := time.Unix(1700000000, 0)

	providers := make(map[string]routing.Provider, targetsPerRoute)
	providerIDs := make([]string, 0, targetsPerRoute)
	rawMeta := json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text","image"],"output_modalities":["text"],"supported_parameters":["temperature","top_p","max_tokens","tools","tool_choice","response_format","seed","stop","frequency_penalty","presence_penalty","logprobs","top_logprobs"]}`)

	for pIdx := range targetsPerRoute {
		pid := uuid.NewString()
		providerIDs = append(providerIDs, pid)
		caps := make([]routing.Capability, 0, capsPerProvider)
		models := make(map[string]json.RawMessage, capsPerProvider/2+1)
		for cIdx := range capsPerProvider {
			model := fmt.Sprintf("model-%04d", cIdx)
			caps = append(caps,
				routing.Capability{Model: model, Operation: "generation", Surface: "openai", Mode: "unary", ToolCalls: true},
				routing.Capability{Model: model, Operation: "generation", Surface: "anthropic", Mode: "unary", ToolCalls: true},
				routing.Capability{Model: model, Operation: "generation", Surface: "gemini", Mode: "unary", ToolCalls: true},
				routing.Capability{Model: model, Operation: "generation", Surface: "gemini", Mode: "streaming", ToolCalls: true},
			)
			if cIdx < 40 {
				models[model] = rawMeta
			}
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
	}

	routes := make(map[string]routing.Route, routeCount)
	for rIdx := range routeCount {
		rid := uuid.NewString()
		slug := fmt.Sprintf("team-route-%03d", rIdx)
		model := fmt.Sprintf("model-%04d", rIdx%40)
		targets := make([]routing.Target, 0, targetsPerRoute)
		for _, pid := range providerIDs {
			tid := uuid.NewString()
			targets = append(targets, routing.Target{
				ID:            tid,
				RoutingID:     tid,
				ProviderID:    pid,
				ProviderModel: model,
				Weight:        1,
				Timeout:       2000,
			})
		}
		routes[slug] = routing.Route{
			ID:             rid,
			Slug:           slug,
			RoutingID:      rid,
			RevisionID:     uuid.NewString(),
			Revision:       1,
			PublishedAt:    now,
			Operations:     []string{"generation"},
			OverallTimeout: 5000,
			MaxAttempts:    targetsPerRoute,
			Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets:        targets,
		}
	}

	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  providers,
		Routes:     routes,
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		b.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, func() time.Time { return now })
	return New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   func() time.Time { return now },
		Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
			return nil
		},
	})
}

func BenchmarkHandlerList(b *testing.B) {
	handler := benchmarkModelsHandler(b, 40, 4, 50)
	req := readRequest("/v1/models")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		handler.List(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func BenchmarkHandlerNativeAnthropic(b *testing.B) {
	handler := benchmarkModelsHandler(b, 40, 4, 50)
	req := readRequest("/anthropic/v1/models")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		handler.Native(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func BenchmarkHandlerNativeGemini(b *testing.B) {
	handler := benchmarkModelsHandler(b, 40, 4, 50)
	req := readRequest("/gemini/v1/models")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		handler.Native(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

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
