package routing

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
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

func wildcardTemplateTestSnapshot(t *testing.T, model string) (Snapshot, string, string) {
	t.Helper()
	openaiProviderID := uuid.NewString()
	duplexProviderID := uuid.NewString()
	openaiRouteID := uuid.NewString()
	openaiTargetID := uuid.NewString()
	duplexRouteID := uuid.NewString()
	duplexTargetID := uuid.NewString()
	credID := uuid.NewString()
	version := 1

	openaiProvider := Provider{
		ID:               openaiProviderID,
		Name:             "openai-wildcard",
		Enabled:          true,
		RevisionID:       uuid.NewString(),
		ActiveCredential: &credID,
		Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1", Endpoint: "https://api.openai.com/v1"},
		Options:          config.Options[string]{VendorID: "openai"},
		Capabilities: []Capability{
			{Model: model, Operation: "embeddings", Surface: "openai", Mode: "unary"},
			{Model: model, Operation: "image_generation", Surface: "openai", Mode: "unary"},
			{Model: model, Operation: "batch", Surface: "openai", Mode: "unary"},
			{Model: model, Operation: "realtime", Surface: "openai", Mode: "realtime"},
			{Model: model, Operation: "realtime", Surface: "openai", Mode: "webrtc"},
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
	duplexProvider := Provider{
		ID:               duplexProviderID,
		Name:             "xai-wildcard",
		Enabled:          true,
		RevisionID:       uuid.NewString(),
		ActiveCredential: &credID,
		Identity:         config.Identity[string]{Kind: "openai_compatible", ProfileID: "xai-realtime", ProfileRevision: "1", Endpoint: "https://api.x.ai/v1"},
		Options:          config.Options[string]{VendorID: "xai"},
		Capabilities: []Capability{
			{Model: model, Operation: "realtime", Surface: "native", Mode: "realtime"},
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

	snapshot := Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers: map[string]Provider{
			openaiProviderID: openaiProvider,
			duplexProviderID: duplexProvider,
		},
		Routes: map[string]Route{
			"openai/*": {
				ID:             openaiRouteID,
				Slug:           "openai/*",
				RoutingID:      openaiRouteID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     []string{"embeddings", "image_generation", "batch", "realtime"},
				Fidelity:       RouteFidelity{Mode: FidelityStrict},
				Targets: []Target{{
					ID:            openaiTargetID,
					RoutingID:     openaiTargetID,
					ProviderID:    openaiProviderID,
					ProviderModel: "*",
					Weight:        1,
					Timeout:       1000,
				}},
			},
			"xai/*": {
				ID:             duplexRouteID,
				Slug:           "xai/*",
				RoutingID:      duplexRouteID,
				OverallTimeout: 3000,
				MaxAttempts:    1,
				Operations:     []string{"realtime"},
				Fidelity:       RouteFidelity{Mode: FidelityStrict},
				Targets: []Target{{
					ID:            duplexTargetID,
					RoutingID:     duplexTargetID,
					ProviderID:    duplexProviderID,
					ProviderModel: "*",
					Weight:        1,
					Timeout:       1000,
				}},
			},
		},
	}
	return snapshot, openaiProviderID, duplexProviderID
}

func TestWildcardTemplateCacheHitsAndFailedCompilations(t *testing.T) {
	t.Parallel()
	const model = "gpt-test-1"
	snapshot, openaiProviderID, duplexProviderID := wildcardTemplateTestSnapshot(t, model)
	view, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}

	openaiRoute, _, ok := view.ResolveBoundRoute("openai/" + model)
	if !ok {
		t.Fatal("ResolveBoundRoute(openai/*) failed")
	}
	duplexRoute, _, ok := view.ResolveBoundRoute("xai/" + model)
	if !ok {
		t.Fatal("ResolveBoundRoute(xai/*) failed")
	}
	openaiTargetID := openaiRoute.Targets[0].ID
	duplexTargetID := duplexRoute.Targets[0].ID

	// Warm all six contract families.
	if tmpl, ok := view.OperationTemplate(&openaiRoute, openaiTargetID, "embeddings"); !ok || tmpl == nil {
		t.Fatal("OperationTemplate failed on miss")
	}
	if tmpl, ok := view.MediaTemplate(&openaiRoute, openaiTargetID, "image_generation"); !ok || tmpl == nil {
		t.Fatal("MediaTemplate failed on miss")
	}
	if tmpl, ok := view.DurableTemplate(&openaiRoute, openaiTargetID); !ok || tmpl == nil {
		t.Fatal("DurableTemplate failed on miss")
	}
	if tmpl, ok := view.RealtimeTemplate(&openaiRoute, openaiTargetID); !ok || tmpl == nil {
		t.Fatal("RealtimeTemplate failed on miss")
	}
	if tmpl, ok := view.WebRTCTemplate(&openaiRoute, openaiTargetID); !ok || tmpl == nil {
		t.Fatal("WebRTCTemplate failed on miss")
	}
	if tmpl, ok := view.DuplexTemplate(&duplexRoute, duplexTargetID); !ok || tmpl == nil {
		t.Fatal("DuplexTemplate failed on miss")
	}

	if got := len(view.snapshot.contracts.wildcardOperations.entries); got != 1 {
		t.Fatalf("wildcardOperations len = %d, want 1", got)
	}
	if got := len(view.snapshot.contracts.wildcardMedia.entries); got != 1 {
		t.Fatalf("wildcardMedia len = %d, want 1", got)
	}
	if got := len(view.snapshot.contracts.wildcardDurable.entries); got != 1 {
		t.Fatalf("wildcardDurable len = %d, want 1", got)
	}
	if got := len(view.snapshot.contracts.wildcardRealtime.entries); got != 1 {
		t.Fatalf("wildcardRealtime len = %d, want 1", got)
	}
	if got := len(view.snapshot.contracts.wildcardWebRTC.entries); got != 1 {
		t.Fatalf("wildcardWebRTC len = %d, want 1", got)
	}
	if got := len(view.snapshot.contracts.wildcardDuplex.entries); got != 1 {
		t.Fatalf("wildcardDuplex len = %d, want 1", got)
	}

	// Failed compilations must not be cached.
	uncatalogedOpenAI, _, ok := view.ResolveBoundRoute("openai/uncataloged-model")
	if !ok {
		t.Fatal("ResolveBoundRoute(openai/uncataloged-model) failed")
	}
	if tmpl, ok := view.DurableTemplate(&uncatalogedOpenAI, openaiTargetID); ok || tmpl != nil {
		t.Fatalf("DurableTemplate(uncataloged) = (%v, %v), want (nil, false)", tmpl, ok)
	}
	if tmpl, ok := view.RealtimeTemplate(&uncatalogedOpenAI, openaiTargetID); ok || tmpl != nil {
		t.Fatalf("RealtimeTemplate(uncataloged) = (%v, %v), want (nil, false)", tmpl, ok)
	}
	if got := len(view.snapshot.contracts.wildcardDurable.entries); got != 1 {
		t.Fatalf("wildcardDurable cached failed compilation: len = %d, want 1", got)
	}
	if got := len(view.snapshot.contracts.wildcardRealtime.entries); got != 1 {
		t.Fatalf("wildcardRealtime cached failed compilation: len = %d, want 1", got)
	}

	// Remove providers from the snapshot; subsequent lookups for cached keys must still hit the cache.
	delete(view.snapshot.Providers, openaiProviderID)
	delete(view.snapshot.Providers, duplexProviderID)

	if tmpl, ok := view.OperationTemplate(&openaiRoute, openaiTargetID, "embeddings"); !ok || tmpl == nil {
		t.Fatal("OperationTemplate did not serve from wildcard cache")
	}
	if tmpl, ok := view.MediaTemplate(&openaiRoute, openaiTargetID, "image_generation"); !ok || tmpl == nil {
		t.Fatal("MediaTemplate did not serve from wildcard cache")
	}
	if tmpl, ok := view.DurableTemplate(&openaiRoute, openaiTargetID); !ok || tmpl == nil {
		t.Fatal("DurableTemplate did not serve from wildcard cache")
	}
	if tmpl, ok := view.RealtimeTemplate(&openaiRoute, openaiTargetID); !ok || tmpl == nil {
		t.Fatal("RealtimeTemplate did not serve from wildcard cache")
	}
	if tmpl, ok := view.WebRTCTemplate(&openaiRoute, openaiTargetID); !ok || tmpl == nil {
		t.Fatal("WebRTCTemplate did not serve from wildcard cache")
	}
	if tmpl, ok := view.DuplexTemplate(&duplexRoute, duplexTargetID); !ok || tmpl == nil {
		t.Fatal("DuplexTemplate did not serve from wildcard cache")
	}
}

func TestWildcardTemplateCacheIsolation(t *testing.T) {
	t.Parallel()
	const model = "gpt-iso-1"
	snapshot, _, _ := wildcardTemplateTestSnapshot(t, model)
	view, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	route, _, ok := view.ResolveBoundRoute("openai/" + model)
	if !ok {
		t.Fatal("ResolveBoundRoute failed")
	}
	targetID := route.Targets[0].ID

	// Mutate template returned on cache miss (first call).
	first, ok := view.RealtimeTemplate(&route, targetID)
	if !ok || first.Model() != model {
		t.Fatalf("first RealtimeTemplate = (%+v, %v)", first, ok)
	}
	first.model = "mutated-on-miss"

	// Mutate template returned on cache hit (second call).
	second, ok := view.RealtimeTemplate(&route, targetID)
	if !ok || second.Model() != model {
		t.Fatalf("second RealtimeTemplate leaked miss mutation: model=%q want %q", second.Model(), model)
	}
	second.model = "mutated-on-hit"

	third, ok := view.RealtimeTemplate(&route, targetID)
	if !ok || third.Model() != model {
		t.Fatalf("third RealtimeTemplate leaked hit mutation: model=%q want %q", third.Model(), model)
	}
}

func TestWildcardTemplateCacheConcurrentReadOnlyViews(t *testing.T) {
	t.Parallel()
	const modelCount = 8
	snapshot, openaiProviderID, duplexProviderID := wildcardTemplateTestSnapshot(t, "gpt-conc-0")
	openai := snapshot.Providers[openaiProviderID]
	duplex := snapshot.Providers[duplexProviderID]
	for i := 1; i < modelCount; i++ {
		m := fmt.Sprintf("gpt-conc-%d", i)
		openai.Capabilities = append(openai.Capabilities,
			Capability{Model: m, Operation: "embeddings", Surface: "openai", Mode: "unary"},
			Capability{Model: m, Operation: "image_generation", Surface: "openai", Mode: "unary"},
			Capability{Model: m, Operation: "batch", Surface: "openai", Mode: "unary"},
			Capability{Model: m, Operation: "realtime", Surface: "openai", Mode: "realtime"},
			Capability{Model: m, Operation: "realtime", Surface: "openai", Mode: "webrtc"},
		)
		duplex.Capabilities = append(duplex.Capabilities,
			Capability{Model: m, Operation: "realtime", Surface: "native", Mode: "realtime"},
		)
	}
	snapshot.Providers[openaiProviderID] = openai
	snapshot.Providers[duplexProviderID] = duplex
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			view := snapshot.ReadOnly()
			for iter := range 20 {
				m := fmt.Sprintf("gpt-conc-%d", (worker+iter)%modelCount)
				openaiRoute, _, ok := view.ResolveBoundRoute("openai/" + m)
				if !ok {
					t.Errorf("ResolveBoundRoute(openai/%s) failed", m)
					return
				}
				tid := openaiRoute.Targets[0].ID
				if tmpl, ok := view.OperationTemplate(&openaiRoute, tid, "embeddings"); !ok || tmpl == nil {
					t.Errorf("OperationTemplate(%s) failed", m)
				}
				if tmpl, ok := view.MediaTemplate(&openaiRoute, tid, "image_generation"); !ok || tmpl == nil {
					t.Errorf("MediaTemplate(%s) failed", m)
				}
				if tmpl, ok := view.DurableTemplate(&openaiRoute, tid); !ok || tmpl.Model() != m {
					t.Errorf("DurableTemplate(%s) = (%v, %v)", m, tmpl, ok)
				}
				if tmpl, ok := view.RealtimeTemplate(&openaiRoute, tid); !ok || tmpl.Model() != m {
					t.Errorf("RealtimeTemplate(%s) = (%v, %v)", m, tmpl, ok)
				}
				if tmpl, ok := view.WebRTCTemplate(&openaiRoute, tid); !ok || !tmpl.WebRTC() {
					t.Errorf("WebRTCTemplate(%s) = (%v, %v)", m, tmpl, ok)
				}
				duplexRoute, _, ok := view.ResolveBoundRoute("xai/" + m)
				if !ok {
					t.Errorf("ResolveBoundRoute(xai/%s) failed", m)
					return
				}
				if tmpl, ok := view.DuplexTemplate(&duplexRoute, duplexRoute.Targets[0].ID); !ok || tmpl == nil {
					t.Errorf("DuplexTemplate(%s) failed", m)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestWildcardTemplateCacheBoundedEviction(t *testing.T) {
	t.Parallel()
	var nilCache *wildcardTemplateCache[int]
	if v, ok := nilCache.get(wildcardTemplateKey{}); ok || v != nil {
		t.Fatal("nil cache did not return empty defaults")
	}
	nilCache.put(wildcardTemplateKey{slug: "a/*"}, new(1))

	cache := newWildcardTemplateCache[int]()
	cache.limit = 3
	key := func(i int) wildcardTemplateKey {
		return wildcardTemplateKey{slug: "openai/*", target: "t1", operation: "embeddings", providerModel: fmt.Sprintf("m-%d", i)}
	}
	cache.put(key(0), nil)
	if len(cache.entries) != 0 {
		t.Fatalf("nil template was cached: len=%d", len(cache.entries))
	}

	for i := range 5 {
		v := i
		cache.put(key(i), &v)
	}
	if got := len(cache.entries); got != 3 {
		t.Fatalf("cache len = %d, want 3", got)
	}
	// Duplicate put for an existing key must not evict another entry.
	dup := 99
	cache.put(key(3), &dup)
	if got := len(cache.entries); got != 3 {
		t.Fatalf("cache len after duplicate put = %d, want 3", got)
	}
	for i := range 2 {
		if _, ok := cache.get(key(i)); ok {
			t.Fatalf("expected evicted key %d to miss", i)
		}
	}
	for i := 2; i < 5; i++ {
		got, ok := cache.get(key(i))
		if !ok || *got != i {
			t.Fatalf("expected retained key %d to hit with value %d, got (%v, %v)", i, i, got, ok)
		}
	}
}

func TestViewWithRouteResetsWildcardTemplateCaches(t *testing.T) {
	t.Parallel()
	const model = "gpt-overlay-1"
	snapshot, _, _ := wildcardTemplateTestSnapshot(t, model)
	base, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}

	baseRoute, _, ok := base.ResolveBoundRoute("openai/" + model)
	if !ok {
		t.Fatal("ResolveBoundRoute failed")
	}
	targetID := baseRoute.Targets[0].ID
	if tmpl, ok := base.OperationTemplate(&baseRoute, targetID, "embeddings"); !ok || tmpl == nil {
		t.Fatal("base OperationTemplate failed")
	}
	if got := len(base.snapshot.contracts.wildcardOperations.entries); got != 1 {
		t.Fatalf("base wildcardOperations len = %d, want 1", got)
	}

	// Create an overlay route with the same wildcard slug but non-strict fidelity and no embeddings op.
	overlay := base.Route("openai/*")
	overlay.Operations = []string{"realtime"}
	derived := base.WithRoute(overlay)

	if got := len(derived.snapshot.contracts.wildcardOperations.entries); got != 0 {
		t.Fatalf("WithRoute retained parent wildcardOperations cache: len=%d", got)
	}
	if got := len(base.snapshot.contracts.wildcardOperations.entries); got != 1 {
		t.Fatalf("WithRoute mutated parent wildcardOperations cache: len=%d", got)
	}

	// Populating derived's cache must not pollute the base view's cache.
	derivedRoute, _, ok := derived.ResolveBoundRoute("openai/" + model)
	if !ok {
		t.Fatal("derived ResolveBoundRoute failed")
	}
	if tmpl, ok := derived.RealtimeTemplate(&derivedRoute, targetID); !ok || tmpl == nil {
		t.Fatal("derived RealtimeTemplate failed")
	}
	if got := len(derived.snapshot.contracts.wildcardRealtime.entries); got != 1 {
		t.Fatalf("derived wildcardRealtime len = %d, want 1", got)
	}
	if got := len(base.snapshot.contracts.wildcardRealtime.entries); got != 0 {
		t.Fatalf("derived cache write leaked into base view: len=%d", got)
	}
}

func TestCompileDurableTargetUsesPrecomputedCapabilitiesAndFallback(t *testing.T) {
	t.Parallel()
	const model = "gpt-batch-1"
	snapshot, openaiProviderID, _ := wildcardTemplateTestSnapshot(t, model)
	view, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	target := Target{ID: uuid.NewString(), ProviderID: openaiProviderID, ProviderModel: model}

	// Compiled provider with Capabilities cleared must still succeed via capabilitySet.
	compiledProvider := view.Provider(openaiProviderID)
	compiledProvider.Capabilities = nil
	tmpl, keep, err := compileDurableTarget(target, compiledProvider)
	if err != nil || !keep || tmpl == nil || tmpl.Model() != model {
		t.Fatalf("compileDurableTarget(compiled, nil Capabilities) = (%+v, %v, %v), want model %q", tmpl, keep, err, model)
	}

	// Uncompiled provider (capabilitySet == nil) falls back to scanning Capabilities.
	uncompiledProvider := snapshot.Providers[openaiProviderID]
	uncompiledProvider.capabilitySet = nil
	tmpl, keep, err = compileDurableTarget(target, uncompiledProvider)
	if err != nil || !keep || tmpl == nil || tmpl.Model() != model {
		t.Fatalf("compileDurableTarget(uncompiled) = (%+v, %v, %v), want model %q", tmpl, keep, err, model)
	}

	// Missing batch capability returns (nil, false, nil).
	missingTarget := target
	missingTarget.ProviderModel = "gpt-no-batch"
	if tmpl, keep, err := compileDurableTarget(missingTarget, compiledProvider); err != nil || keep || tmpl != nil {
		t.Fatalf("compileDurableTarget(missing capability) = (%+v, %v, %v), want (nil, false, nil)", tmpl, keep, err)
	}

	// Non-OpenAI/Azure provider returns (nil, false, nil).
	otherProvider := compiledProvider
	otherProvider.Kind = "anthropic"
	if tmpl, keep, err := compileDurableTarget(target, otherProvider); err != nil || keep || tmpl != nil {
		t.Fatalf("compileDurableTarget(anthropic) = (%+v, %v, %v), want (nil, false, nil)", tmpl, keep, err)
	}
}

func TestProjectRouteSlugsCompiledAndDerived(t *testing.T) {
	t.Parallel()
	a, b := "a", "b"
	snapshot := &Snapshot{Routes: map[string]Route{
		"shared": {Slug: "shared"},
		"beta":   {Slug: "beta", ProjectID: &a},
		"alpha":  {Slug: "alpha", ProjectID: &a},
		"other":  {Slug: "other", ProjectID: &b},
	}}
	snapshot.compileRouteArtifacts()
	view := snapshot.ReadOnly()
	check := func(v *View, project *string, allowed []string, want ...string) {
		t.Helper()
		got := slices.Collect(v.ProjectRouteSlugs(project, allowed))
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	check(view, nil, nil, "shared")
	check(view, &a, nil, "alpha", "beta")
	check(view, &a, []string{})
	check(view, &a, []string{"other", "shared", "beta"}, "beta")
	derived := view.WithRoute(Route{Slug: "new", ProjectID: &b})
	check(derived, &a, nil)
	check(derived, &b, nil, "new")
	check(view, &b, nil, "other")
}
