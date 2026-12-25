package routing

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
)

func cacheTestSnapshot(t *testing.T) (Snapshot, string, string, string) {
	t.Helper()
	providerID := uuid.NewString()
	paidID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	model := "wire-model"
	rawMeta := json.RawMessage(`{"context_length":64000,"max_output_tokens":4096,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["temperature","tools"]}`)

	provider := Provider{
		ID:               providerID,
		Name:             "primary",
		Enabled:          true,
		RevisionID:       uuid.NewString(),
		ActiveCredential: &credID,
		Identity: config.Identity[string]{
			Kind:            "openai",
			ProfileID:       "openai-chat",
			ProfileRevision: "1",
		},
		Options: config.Options[string]{
			VendorID:        "openai",
			SemanticHeaders: map[string]string{"x-custom": "original"},
			Models:          map[string]json.RawMessage{model: rawMeta},
		},
		Capabilities: []Capability{
			{Model: model, Operation: "generation", Surface: "openai", Mode: "unary", ToolCalls: true},
			// Duplicate tuple with ToolCalls: false must not clobber ToolCalls: true.
			{Model: model, Operation: "generation", Surface: "openai", Mode: "unary", ToolCalls: false},
			{Model: model, Operation: "generation", Surface: "openai", Mode: "streaming", ToolCalls: false},
			{Model: model, Operation: "embeddings", Surface: "openai", Mode: "unary", ToolCalls: false},
		},
		Slots: []Slot{{
			ID:                uuid.NewString(),
			Name:              "default",
			Enabled:           true,
			Weight:            1,
			CredentialID:      &credID,
			CredentialVersion: &version,
		}},
	}
	paid := provider
	paid.ID = paidID
	paid.Name = "paid"

	snapshot := Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers:  map[string]Provider{providerID: provider},
		CodePaidConnections: map[string]Provider{
			paidID: paid,
		},
		Routes: map[string]Route{
			"team-model": {
				ID:             routeID,
				Slug:           "team-model",
				RoutingID:      routeID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     []string{"generation"},
				Fidelity:       RouteFidelity{Mode: FidelityTransformed},
				Targets: []Target{{
					ID:            targetID,
					RoutingID:     targetID,
					ProviderID:    providerID,
					ProviderModel: model,
					Weight:        1,
					Timeout:       1000,
				}},
			},
		},
	}
	return snapshot, providerID, paidID, model
}

func TestViewAndPreparePreserveCompiledCaches(t *testing.T) {
	t.Parallel()
	snapshot, providerID, paidID, model := cacheTestSnapshot(t)
	digestBefore, err := snapshot.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	digestAfter, err := snapshot.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if digestBefore != digestAfter {
		t.Fatalf("Snapshot.Digest changed after Compile: before=%s after=%s", digestBefore, digestAfter)
	}
	compiledView, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	views := map[string]*View{
		"ReadOnly":     snapshot.ReadOnly(),
		"CompiledView": compiledView,
	}
	for name, view := range views {
		t.Run(name, func(t *testing.T) {
			pv, ok := view.LookupProvider(providerID)
			if !ok {
				t.Fatal("LookupProvider returned ok=false")
			}
			for label, p := range map[string]Provider{
				"ProviderView.Clone": pv.Clone(),
				"View.Provider":      view.Provider(providerID),
			} {
				if p.metadata == nil {
					t.Fatalf("%s cleared metadata cache", label)
				}
				if p.capabilitySet == nil {
					t.Fatalf("%s cleared capabilitySet cache", label)
				}
				if p.modelOps == nil {
					t.Fatalf("%s cleared modelOps cache", label)
				}
				if p.compiledProfile == nil {
					t.Fatalf("%s cleared compiledProfile cache", label)
				}
			}
			found, ok := view.FindProvider(providerID)
			if !ok || found.metadata == nil || found.capabilitySet == nil || found.modelOps == nil || found.compiledProfile == nil {
				t.Fatalf("FindProvider did not preserve compiled caches: ok=%v metadata=%v capabilitySet=%v modelOps=%v compiledProfile=%v", ok, found.metadata != nil, found.capabilitySet != nil, found.modelOps != nil, found.compiledProfile != nil)
			}
			paid, ok := view.FindCodePaidConnection(paidID)
			if !ok || paid.metadata == nil || paid.capabilitySet == nil || paid.modelOps == nil || paid.compiledProfile == nil {
				t.Fatalf("FindCodePaidConnection did not preserve compiled caches: ok=%v metadata=%v capabilitySet=%v modelOps=%v compiledProfile=%v", ok, paid.metadata != nil, paid.capabilitySet != nil, paid.modelOps != nil, paid.compiledProfile != nil)
			}
			if view.snapshot.artifacts.routeSlugs == nil || view.snapshot.artifacts.routeCapabilities == nil {
				t.Fatalf("view did not preserve compiled route artifacts: slugs=%v caps=%v", view.snapshot.artifacts.routeSlugs != nil, view.snapshot.artifacts.routeCapabilities != nil)
			}

			var preparedProvider Provider
			var preparedCalled bool
			plan, err := Select(view, "team-model", "generation", "openai", "unary", nil, Options{
				Prepare: func(p Provider, _ Target) (*CandidatePreparation, error) {
					preparedCalled = true
					preparedProvider = p
					return nil, nil
				},
			})
			if err != nil || len(plan.Attempts) != 1 || !preparedCalled {
				t.Fatalf("Select with Prepare failed: plan=%+v err=%v called=%v", plan, err, preparedCalled)
			}
			if preparedProvider.metadata == nil || preparedProvider.capabilitySet == nil || preparedProvider.compiledProfile == nil {
				t.Fatalf("candidateEvaluator.applyPrepared cleared caches: metadata=%v capabilitySet=%v compiledProfile=%v", preparedProvider.metadata != nil, preparedProvider.capabilitySet != nil, preparedProvider.compiledProfile != nil)
			}
			if !preparedProvider.Supports(model, "generation", "openai", "unary") || !preparedProvider.SupportsToolCalls(model, "openai", "unary") {
				t.Fatal("prepared provider missing expected capabilities")
			}
		})
	}
}

func TestSnapshotCloneClearsCompiledCaches(t *testing.T) {
	t.Parallel()
	snapshot, providerID, paidID, model := cacheTestSnapshot(t)
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	cloned := snapshot.Clone()
	if cloned.artifacts.routeSlugs != nil || cloned.artifacts.routeCapabilities != nil {
		t.Fatalf("Snapshot.Clone retained compiled route artifacts: slugs=%v caps=%v", cloned.artifacts.routeSlugs != nil, cloned.artifacts.routeCapabilities != nil)
	}
	p := cloned.Providers[providerID]
	if p.metadata != nil || p.capabilitySet != nil || p.modelOps != nil || p.compiledProfile != nil {
		t.Fatalf("Snapshot.Clone retained compiled caches on Providers: metadata=%v capabilitySet=%v modelOps=%v compiledProfile=%v", p.metadata != nil, p.capabilitySet != nil, p.modelOps != nil, p.compiledProfile != nil)
	}
	paid := cloned.CodePaidConnections[paidID]
	if paid.metadata != nil || paid.capabilitySet != nil || paid.modelOps != nil || paid.compiledProfile != nil {
		t.Fatalf("Snapshot.Clone retained compiled caches on CodePaidConnections: metadata=%v capabilitySet=%v modelOps=%v compiledProfile=%v", paid.metadata != nil, paid.capabilitySet != nil, paid.modelOps != nil, paid.compiledProfile != nil)
	}

	// Mutating Capabilities (including ToolCalls), Models, and SemanticHeaders on the cloned snapshot must take effect immediately.
	p.Capabilities = []Capability{
		{Model: model, Operation: "generation", Surface: "openai", Mode: "streaming", ToolCalls: true},
	}
	p.Models[model] = json.RawMessage(`{"context_length":512,"max_output_tokens":128}`)
	p.SemanticHeaders["Host"] = "evil.example"
	cloned.Providers[providerID] = p

	cp := cloned.Providers[providerID]
	if err := cp.Connector().ValidateProfile(); err == nil {
		t.Fatal("mutated cloned snapshot bypassed ValidateProfile for reserved semantic header")
	}
	if cp.Supports(model, "generation", "openai", "unary") {
		t.Fatal("mutated cloned snapshot returned stale Supports=true for removed unary capability")
	}
	if cp.SupportsToolCalls(model, "openai", "unary") {
		t.Fatal("mutated cloned snapshot returned stale SupportsToolCalls=true for removed unary capability")
	}
	if !cp.Supports(model, "generation", "openai", "streaming") || !cp.SupportsToolCalls(model, "openai", "streaming") {
		t.Fatal("mutated cloned snapshot did not reflect new streaming tool-call capability")
	}
	meta, valid := cp.Metadata(model)
	if !valid || meta.ContextLength == nil || *meta.ContextLength != 512 {
		t.Fatalf("mutated cloned snapshot did not reflect new metadata: valid=%v meta=%+v", valid, meta)
	}

	// Original compiled snapshot must remain untouched.
	orig := snapshot.Providers[providerID]
	if !orig.Supports(model, "generation", "openai", "unary") || !orig.SupportsToolCalls(model, "openai", "unary") {
		t.Fatal("original snapshot capabilities were mutated")
	}
	if orig.SupportsToolCalls(model, "openai", "streaming") {
		t.Fatal("original snapshot streaming tool-call capability was mutated")
	}
	origMeta, valid := orig.Metadata(model)
	if !valid || origMeta.ContextLength == nil || *origMeta.ContextLength != 64000 {
		t.Fatalf("original snapshot metadata was mutated: valid=%v meta=%+v", valid, origMeta)
	}
}

func TestProviderViewMatchesProviderAndIsolatesState(t *testing.T) {
	t.Parallel()
	snapshot, providerID, _, model := cacheTestSnapshot(t)
	view, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	pv, ok := view.LookupProvider(providerID)
	if !ok {
		t.Fatal("LookupProvider returned ok=false")
	}
	p := view.Provider(providerID)

	if pv.Enabled() != p.Enabled {
		t.Fatalf("Enabled mismatch: view=%v provider=%v", pv.Enabled(), p.Enabled)
	}
	for _, tc := range []struct {
		model, op, surface, mode string
	}{
		{model, "generation", "openai", "unary"},
		{model, "generation", "openai", "streaming"},
		{model, "embeddings", "openai", "unary"},
		{model, "generation", "anthropic", "unary"},
		{"unknown-model", "generation", "openai", "unary"},
	} {
		if got, want := pv.Supports(tc.model, tc.op, tc.surface, tc.mode), p.Supports(tc.model, tc.op, tc.surface, tc.mode); got != want {
			t.Fatalf("Supports(%+v): view=%v provider=%v", tc, got, want)
		}
		if got, want := pv.SupportsToolCalls(tc.model, tc.surface, tc.mode), p.SupportsToolCalls(tc.model, tc.surface, tc.mode); got != want {
			t.Fatalf("SupportsToolCalls(%+v): view=%v provider=%v", tc, got, want)
		}
	}

	viewMeta, viewValid := pv.Metadata(model)
	provMeta, provValid := p.Metadata(model)
	if viewValid != provValid || !reflect.DeepEqual(viewMeta, provMeta) {
		t.Fatalf("Metadata mismatch: view=(%+v,%v) provider=(%+v,%v)", viewMeta, viewValid, provMeta, provValid)
	}
	// Mutate returned ModelMetadata and confirm shared snapshot state is unaffected.
	*viewMeta.ContextLength = 1
	viewMeta.InputModalities[0] = "mutated"
	(*viewMeta.SupportedParameters)[0] = "mutated"

	freshMeta, freshValid := pv.Metadata(model)
	if !freshValid || *freshMeta.ContextLength != 64000 || freshMeta.InputModalities[0] != "text" || (*freshMeta.SupportedParameters)[0] != "temperature" {
		t.Fatalf("mutating ProviderView.Metadata leaked into snapshot: %+v", freshMeta)
	}

	// Mutate returned Connector config and confirm shared snapshot state is unaffected.
	conn := pv.Connector()
	if !reflect.DeepEqual(conn, p.Connector()) {
		t.Fatalf("Connector mismatch: view=%+v provider=%+v", conn, p.Connector())
	}
	conn.SemanticHeaders["x-custom"] = "mutated"
	conn.Models[model] = json.RawMessage(`{"context_length":1}`)

	freshConn := pv.Connector()
	if freshConn.SemanticHeaders["x-custom"] != "original" {
		t.Fatalf("mutating ProviderView.Connector headers leaked into snapshot: %+v", freshConn.SemanticHeaders)
	}
	if string(freshConn.Models[model]) == `{"context_length":1}` {
		t.Fatal("mutating ProviderView.Connector models leaked into snapshot")
	}

	// Missing provider returns zero ProviderView with safe defaults.
	missing, ok := view.LookupProvider("non-existent")
	if ok || missing.Enabled() || missing.Supports(model, "generation", "openai", "unary") || missing.SupportsToolCalls(model, "openai", "unary") {
		t.Fatalf("unexpected behavior for missing provider view: ok=%v", ok)
	}
	if _, valid := missing.Metadata(model); valid {
		t.Fatal("expected valid=false for missing provider metadata")
	}
}

func TestViewDerivedProviderUsesCompiledCachesWithoutFallback(t *testing.T) {
	t.Parallel()
	snapshot, providerID, _, model := cacheTestSnapshot(t)
	view, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := view.FindProvider(providerID)
	if !ok {
		t.Fatal("FindProvider returned ok=false")
	}

	// Replace the cloned provider's raw JSON and Capabilities slice with sentinel values.
	// If Metadata falls back to json.Unmarshal, decoding "{invalid" would fail (valid=false).
	// If Supports or SupportsToolCalls falls back to scanning p.Capabilities, empty slice would return false.
	p.Models[model] = json.RawMessage(`{invalid json`)
	p.Capabilities = nil

	if !p.Supports(model, "generation", "openai", "unary") {
		t.Fatal("Provider.Supports fell back to linear Capabilities scan on view-derived provider")
	}
	if !p.SupportsToolCalls(model, "openai", "unary") {
		t.Fatal("Provider.SupportsToolCalls fell back to linear Capabilities scan on view-derived provider")
	}
	if p.SupportsToolCalls(model, "openai", "streaming") {
		t.Fatal("Provider.SupportsToolCalls returned true for capability with ToolCalls=false")
	}
	meta, valid := p.Metadata(model)
	if !valid || meta.ContextLength == nil || *meta.ContextLength != 64000 {
		t.Fatalf("Provider.Metadata fell back to json.Unmarshal on view-derived provider: valid=%v meta=%+v", valid, meta)
	}
}

func TestViewRouteArtifactsPrecomputedAndIsolated(t *testing.T) {
	t.Parallel()
	snapshot, providerID, _, model := cacheTestSnapshot(t)
	secondRouteID := uuid.NewString()
	secondTargetID := uuid.NewString()
	snapshot.Routes["alpha-model"] = Route{
		ID:             secondRouteID,
		Slug:           "alpha-model",
		RoutingID:      secondRouteID,
		OverallTimeout: 3000,
		MaxAttempts:    1,
		Operations:     []string{"embeddings"},
		Fidelity:       RouteFidelity{Mode: FidelityTransformed},
		Targets: []Target{{
			ID:            secondTargetID,
			RoutingID:     secondTargetID,
			ProviderID:    providerID,
			ProviderModel: model,
			Weight:        1,
			Timeout:       1000,
		}},
	}
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}

	compiledView, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	for name, view := range map[string]*View{
		"ReadOnly":     snapshot.ReadOnly(),
		"CompiledView": compiledView,
	} {
		t.Run(name, func(t *testing.T) {
			slugs := view.RouteSlugs()
			if !reflect.DeepEqual(slugs, []string{"alpha-model", "team-model"}) {
				t.Fatalf("RouteSlugs = %v, want [alpha-model team-model]", slugs)
			}
			slugs[0] = "mutated"
			if fresh := view.RouteSlugs(); !reflect.DeepEqual(fresh, []string{"alpha-model", "team-model"}) {
				t.Fatalf("mutating RouteSlugs leaked into snapshot: %v", fresh)
			}

			caps, ok := view.RouteCapabilities("team-model")
			if !ok {
				t.Fatal("RouteCapabilities(team-model) returned ok=false")
			}
			want := EffectiveCapabilities(view, view.Route("team-model"))
			if !reflect.DeepEqual(caps, want) {
				t.Fatalf("RouteCapabilities mismatch: got %+v want %+v", caps, want)
			}
			if _, ok := view.RouteCapabilities("missing"); ok {
				t.Fatal("RouteCapabilities(missing) returned ok=true")
			}

			// Mutate every mutable field of the returned RouteCapabilities and verify isolation.
			caps.Operations[0] = "mutated"
			caps.OperationSupport["generation"] = "mutated"
			caps.InputModalities[0] = "mutated"
			caps.OutputModalities[0] = "mutated"
			*caps.ContextLength = 1
			*caps.MaxOutputTokens = 1
			(*caps.SupportedParameters)[0] = "mutated"
			caps.Unknown = append(caps.Unknown, "mutated")

			fresh, ok := view.RouteCapabilities("team-model")
			if !ok || !reflect.DeepEqual(fresh, want) {
				t.Fatalf("mutating RouteCapabilities leaked into compiled cache: got %+v want %+v", fresh, want)
			}

			// Regression guard: corrupt raw provider data on the internal snapshot.
			// RouteCapabilities must read precomputed artifacts without recomputing.
			corrupted := snapshot.ReadOnly()
			p := corrupted.snapshot.Providers[providerID]
			p.Capabilities = nil
			p.modelOps = nil
			p.metadata = nil
			p.Models[model] = json.RawMessage(`{invalid`)
			corrupted.snapshot.Providers[providerID] = p
			precomputed, ok := corrupted.RouteCapabilities("team-model")
			if !ok || !reflect.DeepEqual(precomputed, want) {
				t.Fatalf("RouteCapabilities recomputed instead of reading precomputed artifacts: got %+v want %+v", precomputed, want)
			}

			// WithRoute must not return stale slugs or capabilities and must not mutate the base view.
			custom := view.Route("team-model")
			custom.Slug = "custom-route"
			custom.Operations = []string{"embeddings"}
			derived := view.WithRoute(custom)
			if got := derived.RouteSlugs(); !reflect.DeepEqual(got, []string{"custom-route"}) {
				t.Fatalf("WithRoute returned stale slugs: %v", got)
			}
			if _, ok := derived.RouteCapabilities("team-model"); ok {
				t.Fatal("WithRoute returned stale capabilities for removed slug")
			}
			derivedCaps, ok := derived.RouteCapabilities("custom-route")
			if !ok || !reflect.DeepEqual(derivedCaps.Operations, []string{"embeddings"}) {
				t.Fatalf("WithRoute capabilities = (%+v, %v), want embeddings", derivedCaps, ok)
			}
			if got := view.RouteSlugs(); !reflect.DeepEqual(got, []string{"alpha-model", "team-model"}) {
				t.Fatalf("WithRoute mutated base view slugs: %v", got)
			}

			// Historical must compute fresh slugs and capabilities for the historical provider and route.
			histProvider := view.Provider(providerID)
			histProvider.Models[model] = json.RawMessage(`{"context_length":1024,"max_output_tokens":256,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["seed"]}`)
			histRoute := view.Route("team-model")
			histRoute.Slug = "historical-model"
			historical, err := view.Historical(histProvider, histRoute)
			if err != nil {
				t.Fatal(err)
			}
			if got := historical.RouteSlugs(); !reflect.DeepEqual(got, []string{"historical-model"}) {
				t.Fatalf("Historical slugs = %v, want [historical-model]", got)
			}
			histCaps, ok := historical.RouteCapabilities("historical-model")
			if !ok || histCaps.ContextLength == nil || *histCaps.ContextLength != 1024 || histCaps.SupportedParameters == nil || !reflect.DeepEqual(*histCaps.SupportedParameters, []string{"seed"}) {
				t.Fatalf("Historical capabilities = (%+v, %v), want context_length=1024 and seed", histCaps, ok)
			}
		})
	}
}

func TestIntersectMetadataStringsEdgeCases(t *testing.T) {
	t.Parallel()
	get := func(m ModelMetadata) ([]string, bool) {
		if m.SupportedParameters == nil {
			return nil, false
		}
		return *m.SupportedParameters, true
	}
	if vals, ok := intersectMetadataStrings(nil, get); ok || vals != nil {
		t.Fatalf("empty considered: got (%v, %v), want (nil, false)", vals, ok)
	}
	empty := []string{}
	single := []ModelMetadata{{SupportedParameters: &empty}}
	if vals, ok := intersectMetadataStrings(single, get); !ok || vals == nil || len(vals) != 0 {
		t.Fatalf("single empty known: got (%#v, %v), want ([]string{}, true)", vals, ok)
	}
	a := []string{"b", "a", "b", "c"}
	b := []string{"c", "a", "d"}
	multi := []ModelMetadata{{SupportedParameters: &a}, {SupportedParameters: &b}}
	if vals, ok := intersectMetadataStrings(multi, get); !ok || !reflect.DeepEqual(vals, []string{"a", "c"}) {
		t.Fatalf("multi intersection: got (%v, %v), want ([a c], true)", vals, ok)
	}
	disjoint := []ModelMetadata{{SupportedParameters: &a}, {SupportedParameters: &[]string{"z"}}}
	if vals, ok := intersectMetadataStrings(disjoint, get); !ok || vals == nil || len(vals) != 0 {
		t.Fatalf("disjoint intersection: got (%#v, %v), want ([]string{}, true)", vals, ok)
	}
	withUnknown := []ModelMetadata{{SupportedParameters: &empty}, {SupportedParameters: nil}}
	if vals, ok := intersectMetadataStrings(withUnknown, get); ok || vals != nil {
		t.Fatalf("known empty followed by unknown: got (%v, %v), want (nil, false)", vals, ok)
	}
}
