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

func benchmarkTemplateView(b *testing.B, capCount int) (*View, Route, Route, string) {
	b.Helper()
	providerID := uuid.NewString()
	fixedRouteID := uuid.NewString()
	fixedTargetID := uuid.NewString()
	wildcardRouteID := uuid.NewString()
	wildcardTargetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1

	targetModel := fmt.Sprintf("gpt-model-%04d", capCount-1)
	caps := make([]Capability, 0, capCount+4)
	for i := range capCount {
		model := fmt.Sprintf("gpt-model-%04d", i)
		caps = append(caps, Capability{
			Model:     model,
			Operation: "generation",
			Surface:   "openai",
			Mode:      "unary",
		})
	}
	caps = append(caps,
		Capability{Model: targetModel, Operation: "embeddings", Surface: "openai", Mode: "unary"},
		Capability{Model: targetModel, Operation: "image_generation", Surface: "openai", Mode: "unary"},
		Capability{Model: targetModel, Operation: "batch", Surface: "openai", Mode: "unary"},
		Capability{Model: targetModel, Operation: "realtime", Surface: "openai", Mode: "realtime"},
	)

	ops := []string{"embeddings", "image_generation", "batch", "realtime"}
	snapshot := Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers: map[string]Provider{
			providerID: {
				ID:               providerID,
				Name:             "bench-openai",
				Enabled:          true,
				RevisionID:       uuid.NewString(),
				ActiveCredential: &credID,
				Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1", Endpoint: "https://api.openai.com/v1"},
				Options:          config.Options[string]{VendorID: "openai"},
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
			"fixed-openai": {
				ID:             fixedRouteID,
				Slug:           "fixed-openai",
				RoutingID:      fixedRouteID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     ops,
				Fidelity:       RouteFidelity{Mode: FidelityStrict},
				Targets: []Target{{
					ID:            fixedTargetID,
					RoutingID:     fixedTargetID,
					ProviderID:    providerID,
					ProviderModel: targetModel,
					Weight:        1,
					Timeout:       1000,
				}},
			},
			"openai/*": {
				ID:             wildcardRouteID,
				Slug:           "openai/*",
				RoutingID:      wildcardRouteID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     ops,
				Fidelity:       RouteFidelity{Mode: FidelityStrict},
				Targets: []Target{{
					ID:            wildcardTargetID,
					RoutingID:     wildcardTargetID,
					ProviderID:    providerID,
					ProviderModel: "*",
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
	fixedRoute, _, ok := view.ResolveBoundRoute("fixed-openai")
	if !ok {
		b.Fatal("ResolveBoundRoute(fixed-openai) failed")
	}
	wildcardRoute, _, ok := view.ResolveBoundRoute("openai/" + targetModel)
	if !ok {
		b.Fatal("ResolveBoundRoute(openai/*) failed")
	}
	return view, fixedRoute, wildcardRoute, targetModel
}

func BenchmarkViewOperationTemplate(b *testing.B) {
	view, fixedRoute, wildcardRoute, _ := benchmarkTemplateView(b, 200)
	b.Run("fixed", func(b *testing.B) {
		targetID := fixedRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.OperationTemplate(&fixedRoute, targetID, "embeddings")
			if !ok || tmpl == nil {
				b.Fatal("OperationTemplate(fixed) failed")
			}
		}
	})
	b.Run("wildcard", func(b *testing.B) {
		targetID := wildcardRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.OperationTemplate(&wildcardRoute, targetID, "embeddings")
			if !ok || tmpl == nil {
				b.Fatal("OperationTemplate(wildcard) failed")
			}
		}
	})
}

func BenchmarkViewMediaTemplate(b *testing.B) {
	view, fixedRoute, wildcardRoute, _ := benchmarkTemplateView(b, 200)
	b.Run("fixed", func(b *testing.B) {
		targetID := fixedRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.MediaTemplate(&fixedRoute, targetID, "image_generation")
			if !ok || tmpl == nil {
				b.Fatal("MediaTemplate(fixed) failed")
			}
		}
	})
	b.Run("wildcard", func(b *testing.B) {
		targetID := wildcardRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.MediaTemplate(&wildcardRoute, targetID, "image_generation")
			if !ok || tmpl == nil {
				b.Fatal("MediaTemplate(wildcard) failed")
			}
		}
	})
}

func BenchmarkViewDurableTemplate(b *testing.B) {
	view, fixedRoute, wildcardRoute, _ := benchmarkTemplateView(b, 200)
	b.Run("fixed", func(b *testing.B) {
		targetID := fixedRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.DurableTemplate(&fixedRoute, targetID)
			if !ok || tmpl == nil {
				b.Fatal("DurableTemplate(fixed) failed")
			}
		}
	})
	b.Run("wildcard", func(b *testing.B) {
		targetID := wildcardRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.DurableTemplate(&wildcardRoute, targetID)
			if !ok || tmpl == nil {
				b.Fatal("DurableTemplate(wildcard) failed")
			}
		}
	})
}

func BenchmarkViewRealtimeTemplate(b *testing.B) {
	view, fixedRoute, wildcardRoute, _ := benchmarkTemplateView(b, 200)
	b.Run("fixed", func(b *testing.B) {
		targetID := fixedRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.RealtimeTemplate(&fixedRoute, targetID)
			if !ok || tmpl == nil {
				b.Fatal("RealtimeTemplate(fixed) failed")
			}
		}
	})
	b.Run("wildcard", func(b *testing.B) {
		targetID := wildcardRoute.Targets[0].ID
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tmpl, ok := view.RealtimeTemplate(&wildcardRoute, targetID)
			if !ok || tmpl == nil {
				b.Fatal("RealtimeTemplate(wildcard) failed")
			}
		}
	})
}

func BenchmarkProjectRouteSlugs(b *testing.B) {
	for _, otherRoutes := range []int{0, 100, 10000} {
		b.Run(fmt.Sprintf("other_routes_%d", otherRoutes), func(b *testing.B) {
			project, other := "mine", "other"
			snapshot := &Snapshot{Routes: map[string]Route{"visible": {Slug: "visible", ProjectID: &project}}}
			for i := range otherRoutes {
				slug := fmt.Sprintf("route-%d", i)
				snapshot.Routes[slug] = Route{Slug: slug, ProjectID: &other}
			}
			snapshot.compileRouteArtifacts()
			view := snapshot.ReadOnly()
			b.ReportAllocs()
			for b.Loop() {
				for slug := range view.ProjectRouteSlugs(&project, nil) {
					if slug != "visible" {
						b.Fatal(slug)
					}
				}
			}
		})
	}
}
