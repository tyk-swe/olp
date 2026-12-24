package routing

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
)

func benchmarkCompiledView(b *testing.B, capCount int) (*View, string, string) {
	b.Helper()
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	caps := make([]Capability, 0, capCount)
	models := make(map[string]json.RawMessage, 20)
	for i := range capCount {
		model := fmt.Sprintf("model-%04d", i)
		caps = append(caps, Capability{
			Model:     model,
			Operation: "generation",
			Surface:   "openai",
			Mode:      "unary",
			ToolCalls: i == capCount-1,
		})
	}
	targetModel := fmt.Sprintf("model-%04d", capCount-1)
	for i := range 20 {
		name := fmt.Sprintf("model-%04d", i)
		models[name] = json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["temperature","top_p","tools"]}`)
	}
	models[targetModel] = json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["temperature","top_p","tools"]}`)

	snapshot := Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers: map[string]Provider{
			providerID: {
				ID:               providerID,
				Name:             "bench-provider",
				Enabled:          true,
				RevisionID:       uuid.NewString(),
				ActiveCredential: &credID,
				Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
				Options:          config.Options[string]{VendorID: "openai", Models: models},
				Capabilities:     caps,
				Slots: []Slot{{
					ID:                uuid.NewString(),
					Name:              "default",
					Enabled:           true,
					Weight:            1,
					CredentialID:      &credID,
					CredentialVersion: &version,
				}},
			},
		},
		Routes: map[string]Route{
			"bench-route": {
				ID:             routeID,
				Slug:           "bench-route",
				RoutingID:      routeID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     []string{"generation"},
				Fidelity:       RouteFidelity{Mode: FidelityTransformed},
				Targets: []Target{{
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
	return view, providerID, targetModel
}

func BenchmarkViewRouteSlugs(b *testing.B) {
	view, _, _ := benchmarkCompiledView(b, 200)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		slugs := view.RouteSlugs()
		if len(slugs) != 1 || slugs[0] != "bench-route" {
			b.Fatalf("unexpected slugs: %v", slugs)
		}
	}
}

func BenchmarkViewRouteCapabilities(b *testing.B) {
	view, _, _ := benchmarkCompiledView(b, 200)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		caps, ok := view.RouteCapabilities("bench-route")
		if !ok || caps.ContextLength == nil {
			b.Fatalf("unexpected capabilities: %+v %v", caps, ok)
		}
	}
}

func BenchmarkViewLookupProvider(b *testing.B) {
	view, providerID, _ := benchmarkCompiledView(b, 200)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		pv, ok := view.LookupProvider(providerID)
		if !ok || pv.RevisionID() == "" {
			b.Fatal("missing provider")
		}
	}
}

func BenchmarkViewFindProvider(b *testing.B) {
	view, providerID, _ := benchmarkCompiledView(b, 200)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		p, ok := view.FindProvider(providerID)
		if !ok || p.RevisionID == "" {
			b.Fatal("missing provider")
		}
	}
}

func BenchmarkViewProviderSupports(b *testing.B) {
	view, providerID, targetModel := benchmarkCompiledView(b, 200)
	p := view.Provider(providerID)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !p.Supports(targetModel, "generation", "openai", "unary") {
			b.Fatal("expected capability support")
		}
	}
}

func BenchmarkViewProviderSupportsToolCalls(b *testing.B) {
	view, providerID, targetModel := benchmarkCompiledView(b, 200)
	p := view.Provider(providerID)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !p.SupportsToolCalls(targetModel, "openai", "unary") {
			b.Fatal("expected tool calls support")
		}
	}
}

func BenchmarkViewProviderMetadata(b *testing.B) {
	view, providerID, targetModel := benchmarkCompiledView(b, 200)
	p := view.Provider(providerID)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m, ok := p.Metadata(targetModel)
		if !ok || m.ContextLength == nil {
			b.Fatal("expected metadata")
		}
	}
}

func BenchmarkCandidateEvaluatorApplyPrepared(b *testing.B) {
	view, providerID, targetModel := benchmarkCompiledView(b, 200)
	provider, ok := view.lookupProvider(providerID)
	if !ok {
		b.Fatal("missing provider")
	}
	target := view.Route("bench-route").Targets[0]
	eval := candidateEvaluator{
		operation: "generation",
		options: Options{
			Prepare: func(p Provider, t Target) (*CandidatePreparation, error) {
				if !p.Supports(t.ProviderModel, "generation", "openai", "unary") {
					b.Fatal("expected support")
				}
				if !p.SupportsToolCalls(t.ProviderModel, "openai", "unary") {
					b.Fatal("expected tool calls")
				}
				if _, valid := p.Metadata(targetModel); !valid {
					b.Fatal("expected metadata")
				}
				return nil, nil
			},
		},
	}
	row := rankedCandidate{provider: provider, target: target}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if reason := eval.applyPrepared(&row); reason != "" {
			b.Fatalf("unexpected reason: %s", reason)
		}
	}
}
