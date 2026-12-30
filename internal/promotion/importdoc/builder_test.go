package importdoc

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors"
)

func TestSanitizeName(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "simple lowercase", raw: "openai", want: "openai"},
		{name: "mixed case and spaces", raw: "  My Custom_Provider!  ", want: "my-custom-provider"},
		{name: "collapses repeated punctuation", raw: "azure///gpt..4o---prod", want: "azure-gpt-4o-prod"},
		{name: "trims leading and trailing symbols", raw: "---vLLM___", want: "vllm"},
		{name: "empty fallback", raw: "   ", want: "provider"},
		{name: "symbols only fallback", raw: "!!!@@@###", want: "provider"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeName(tc.raw); got != tc.want {
				t.Fatalf("SanitizeName(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSanitizeRouteSlug(t *testing.T) {
	longRaw := "org " + strings.Repeat("a", 140)
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "valid slug preserved", raw: "gpt-4o_mini:v1@prod.us", want: "gpt-4o_mini:v1@prod.us"},
		{name: "spaces trimmed for valid slug", raw: "  claude-3.5  ", want: "claude-3.5"},
		{name: "slashes and spaces become dashes", raw: "openai/gpt 4o", want: "openai-gpt-4o"},
		{name: "leading punctuation stripped", raw: "---._model-1---", want: "model-1"},
		{name: "truncated to 128 chars", raw: longRaw, want: "org-" + strings.Repeat("a", 124)},
		{name: "empty fallback", raw: "   ", want: "route"},
		{name: "symbols only fallback", raw: "///---", want: "route"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeRouteSlug(tc.raw); got != tc.want {
				t.Fatalf("SanitizeRouteSlug(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestEnsureProviderDeduplicationTruncationAndCollision(t *testing.T) {
	b := NewBuilder()

	// Same provider key deduplicates and propagates InlineSecretStripped on reuse.
	first := b.EnsureProvider(ProviderSpec{
		BaseName:             "openai",
		Kind:                 connectors.KindOpenAI,
		AuthMode:             connectors.AuthAPIKey,
		SourceEnv:            "OPENAI_API_KEY",
		InlineSecretStripped: false,
	})
	second := b.EnsureProvider(ProviderSpec{
		BaseName:             "openai",
		Kind:                 connectors.KindOpenAI,
		AuthMode:             connectors.AuthAPIKey,
		SourceEnv:            "OPENAI_API_KEY",
		InlineSecretStripped: true,
	})
	if first != second {
		t.Fatalf("expected identical provider key to return same *Provider instance")
	}
	if first.Name != "openai" {
		t.Fatalf("first.Name = %q, want %q", first.Name, "openai")
	}
	_, slots := b.Build()
	if len(slots) != 1 || !slots[0].InlineSecretStripped {
		t.Fatalf("expected inlineSecretStripped to propagate to true on reuse")
	}

	// Different credential identity produces a suffixed collision name.
	third := b.EnsureProvider(ProviderSpec{
		BaseName:             "openai",
		Kind:                 connectors.KindOpenAI,
		AuthMode:             connectors.AuthAPIKey,
		SourceEnv:            "OPENAI_API_KEY_ALT",
		InlineSecretStripped: false,
	})
	if third == first {
		t.Fatalf("expected different SourceEnv to allocate a distinct provider")
	}
	if third.Name != "openai-2" {
		t.Fatalf("third.Name = %q, want %q", third.Name, "openai-2")
	}

	// Inline secret without SourceEnv uses "__inline__" identity, distinct from empty secret.
	inlineProv := b.EnsureProvider(ProviderSpec{
		BaseName:             "openai",
		Kind:                 connectors.KindOpenAI,
		AuthMode:             connectors.AuthAPIKey,
		InlineSecretStripped: true,
	})
	if inlineProv.Name != "openai-3" {
		t.Fatalf("inlineProv.Name = %q, want %q", inlineProv.Name, "openai-3")
	}
	inlineAgain := b.EnsureProvider(ProviderSpec{
		BaseName:             "openai",
		Kind:                 connectors.KindOpenAI,
		AuthMode:             connectors.AuthAPIKey,
		InlineSecretStripped: true,
	})
	if inlineAgain != inlineProv {
		t.Fatalf("expected repeated inline provider to deduplicate")
	}

	// Base names longer than 90 characters are truncated to 90 before suffixing.
	longBase := strings.Repeat("p", 105)
	long1 := b.EnsureProvider(ProviderSpec{
		BaseName: longBase,
		Kind:     connectors.KindOpenAICompatible,
		AuthMode: connectors.AuthNone,
		Endpoint: "https://one.example.com",
	})
	long2 := b.EnsureProvider(ProviderSpec{
		BaseName: longBase,
		Kind:     connectors.KindOpenAICompatible,
		AuthMode: connectors.AuthNone,
		Endpoint: "https://two.example.com",
	})
	wantBase := strings.Repeat("p", 90)
	if long1.Name != wantBase {
		t.Fatalf("len(long1.Name) = %d, want 90 (%q)", len(long1.Name), wantBase)
	}
	if long2.Name != wantBase+"-2" {
		t.Fatalf("long2.Name = %q, want %q", long2.Name, wantBase+"-2")
	}
}

func TestAllocateRouteSlugNormalizationAnd128CharCollision(t *testing.T) {
	b := NewBuilder()

	slug1, norm1 := b.AllocateRouteSlug("gpt-4o")
	if slug1 != "gpt-4o" || norm1 {
		t.Fatalf("AllocateRouteSlug(gpt-4o) = (%q, %v), want (%q, false)", slug1, norm1, "gpt-4o")
	}

	// Collision on already-valid slug does not report normalized=true.
	slug2, norm2 := b.AllocateRouteSlug("gpt-4o")
	if slug2 != "gpt-4o-2" || norm2 {
		t.Fatalf("AllocateRouteSlug(gpt-4o) collision = (%q, %v), want (%q, false)", slug2, norm2, "gpt-4o-2")
	}

	// Raw value needing sanitization reports normalized=true.
	slug3, norm3 := b.AllocateRouteSlug("openai/gpt 4o")
	if slug3 != "openai-gpt-4o" || !norm3 {
		t.Fatalf("AllocateRouteSlug(openai/gpt 4o) = (%q, %v), want (%q, true)", slug3, norm3, "openai-gpt-4o")
	}

	// 128-character slug collisions truncate baseSlug to fit suffix within 128 characters.
	maxSlug := strings.Repeat("r", 128)
	first, firstNorm := b.AllocateRouteSlug(maxSlug)
	if first != maxSlug || firstNorm {
		t.Fatalf("first 128-char slug = (%q, %v), want len 128 and norm=false", first, firstNorm)
	}
	for n := 2; n <= 10; n++ {
		got, gotNorm := b.AllocateRouteSlug(maxSlug)
		if gotNorm {
			t.Fatalf("iteration %d: unexpected normalized=true", n)
		}
		if len(got) != 128 {
			t.Fatalf("iteration %d: len(%q) = %d, want 128", n, got, len(got))
		}
		if n == 2 && !strings.HasSuffix(got, "-2") {
			t.Fatalf("iteration 2: got %q, want -2 suffix", got)
		}
		if n == 10 && !strings.HasSuffix(got, "-10") {
			t.Fatalf("iteration 10: got %q, want -10 suffix", got)
		}
	}
}

func TestBuilderBuildSortingDefaultsAndCredentials(t *testing.T) {
	b := NewBuilder()

	// Register providers in unsorted order, including case-insensitive tie-breaker.
	pZeta := b.EnsureProvider(ProviderSpec{
		BaseName:             "zeta",
		Kind:                 connectors.KindAzureOpenAI,
		AuthMode:             connectors.AuthAPIKey,
		Endpoint:             "https://example.openai.azure.com",
		Deployment:           "gpt-4o-deploy",
		APIVersion:           "2024-10-21",
		SourceEnv:            "AZURE_API_KEY",
		InlineSecretStripped: true,
	})
	pZeta.AddModel("z-model")
	pZeta.AddModel("a-model")

	pAlphaUpper := b.EnsureProvider(ProviderSpec{
		BaseName: "Alpha",
		Kind:     connectors.KindOpenAICompatible,
		AuthMode: connectors.AuthNone,
		Endpoint: "http://vllm.local:8000",
	})
	pAlphaUpper.AddModel("llama-3")

	pAlphaLower := b.EnsureProvider(ProviderSpec{
		BaseName:     "alpha",
		Kind:         connectors.KindVertexAI,
		AuthMode:     connectors.AuthADC,
		CloudProject: "my-proj",
		CloudRegion:  "us-central1",
	})
	pAlphaLower.AddModel("gemini-2.5-pro")

	fb := []contract.RouteFallback{{Route: "a-route", On: []contract.FallbackCondition{"exhausted"}}}
	b.AddRoute(&Route{
		Slug:             "z-route",
		Operations:       []string{"generation"},
		OverallTimeoutMS: 60000,
		MaxAttempts:      2,
		Targets: []contract.ConfigurationRouteTarget{
			{Provider: pZeta.Name, ProviderModel: "a-model", TimeoutMs: 30000, Weight: 1},
		},
		Fallbacks: fb,
	})
	b.AddRoute(&Route{
		Slug:             "a-route",
		Operations:       []string{"generation"},
		OverallTimeoutMS: 30000,
		MaxAttempts:      1,
		Targets: []contract.ConfigurationRouteTarget{
			{Provider: pAlphaLower.Name, ProviderModel: "gemini-2.5-pro", TimeoutMs: 30000, Weight: 1},
		},
	})

	if b.RouteCount() != 2 {
		t.Fatalf("RouteCount() = %d, want 2", b.RouteCount())
	}

	doc, creds := b.Build()

	if doc.ApiVersion != contract.ConfigurationDocumentApiVersionOpenllmproxyDevconfigv2 {
		t.Fatalf("ApiVersion = %q, want v2", doc.ApiVersion)
	}
	if doc.Projects == nil || len(doc.Projects) != 0 {
		t.Fatalf("Projects = %#v, want empty non-nil slice", doc.Projects)
	}
	if !doc.Pricing.IsNull() {
		t.Fatalf("expected Pricing to be null")
	}

	// Providers sorted case-insensitively with case-sensitive tie-breaker: "Alpha", "alpha", "zeta".
	if len(doc.Providers) != 3 {
		t.Fatalf("len(doc.Providers) = %d, want 3", len(doc.Providers))
	}
	gotNames := []string{doc.Providers[0].Name, doc.Providers[1].Name, doc.Providers[2].Name}
	wantNames := []string{"Alpha", "alpha", "zeta"}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Fatalf("provider[%d].Name = %q, want %q (all=%v)", i, gotNames[i], wantNames[i], gotNames)
		}
	}

	// Verify AuthNone provider has null CredentialRef and default primary slot settings.
	alphaEntry := doc.Providers[0]
	if len(alphaEntry.Slots) != 1 {
		t.Fatalf("expected 1 slot, got %d", len(alphaEntry.Slots))
	}
	slot := alphaEntry.Slots[0]
	if slot.Name != "primary" || !slot.IsDefault || !slot.Enabled || slot.Position != 0 || slot.Priority != 0 || slot.Weight != 1 {
		t.Fatalf("unexpected default slot fields: %+v", slot)
	}
	if !slot.CredentialRef.IsNull() {
		t.Fatalf("expected null CredentialRef for AuthNone provider")
	}
	if !slot.Limits.MaxConcurrency.IsNull() || !slot.Limits.RequestsPerMinute.IsNull() || !slot.Limits.TokensPerMinute.IsNull() {
		t.Fatalf("expected null slot limits")
	}
	if slot.Restrictions.AllowedApiKeys == nil || slot.Restrictions.AllowedModels == nil || slot.Restrictions.AllowedRoutes == nil {
		t.Fatalf("expected non-nil empty restriction slices")
	}

	// Verify VertexAI nullable fields and ProfileDefaults.
	vertexEntry := doc.Providers[1]
	wantProfileID, wantProfileRev := connectors.ProfileDefaults(connectors.KindVertexAI, "", "")
	if vertexEntry.Configuration.ProfileId != wantProfileID || vertexEntry.Configuration.ProfileRevision != wantProfileRev {
		t.Fatalf("ProfileDefaults mismatch: got (%q, %q), want (%q, %q)",
			vertexEntry.Configuration.ProfileId, vertexEntry.Configuration.ProfileRevision, wantProfileID, wantProfileRev)
	}
	if got, err := vertexEntry.Configuration.CloudProject.Get(); err != nil || got != "my-proj" {
		t.Fatalf("CloudProject = (%q, %v), want my-proj", got, err)
	}
	if got, err := vertexEntry.Configuration.CloudRegion.Get(); err != nil || got != "us-central1" {
		t.Fatalf("CloudRegion = (%q, %v), want us-central1", got, err)
	}
	if vertexEntry.Configuration.Endpoint.IsSpecified() {
		t.Fatalf("expected unset Endpoint to remain unspecified")
	}

	// Verify Azure provider models are sorted and credential slot is wired.
	zetaEntry := doc.Providers[2]
	if len(zetaEntry.Models) != 2 || zetaEntry.Models[0].UpstreamModel != "a-model" || zetaEntry.Models[1].UpstreamModel != "z-model" {
		t.Fatalf("models not sorted by UpstreamModel: %+v", zetaEntry.Models)
	}
	if ref, err := zetaEntry.Slots[0].CredentialRef.Get(); err != nil || ref != "zeta/primary" {
		t.Fatalf("CredentialRef = (%q, %v), want zeta/primary", ref, err)
	}
	if len(creds) != 1 {
		t.Fatalf("len(creds) = %d, want 1", len(creds))
	}
	if creds[0].CredentialRef != "zeta/primary" || creds[0].Provider != "zeta" || !creds[0].InlineSecretStripped {
		t.Fatalf("unexpected CredentialSlot: %+v", creds[0])
	}
	if creds[0].SourceEnv == nil || *creds[0].SourceEnv != "AZURE_API_KEY" {
		t.Fatalf("SourceEnv = %v, want AZURE_API_KEY", creds[0].SourceEnv)
	}

	// Verify routes are sorted by slug and Fallbacks pointer is only set when non-empty.
	if len(doc.Routes) != 2 || doc.Routes[0].Slug != "a-route" || doc.Routes[1].Slug != "z-route" {
		t.Fatalf("routes not sorted by slug: %+v", doc.Routes)
	}
	if doc.Routes[0].Fallbacks != nil {
		t.Fatalf("expected nil Fallbacks when route has no fallbacks")
	}
	if doc.Routes[1].Fallbacks == nil || len(*doc.Routes[1].Fallbacks) != 1 {
		t.Fatalf("expected 1 fallback on z-route, got %+v", doc.Routes[1].Fallbacks)
	}
}
