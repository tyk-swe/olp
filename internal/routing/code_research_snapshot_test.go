package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/config"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/plans"
)

func TestLegacyTranslationFlagsPreserveSnapshotDigest(t *testing.T) {
	const legacy = `{"code_routes":{"coding":{"chat_to_antigravity":true,"messages_to_codex":true,"id":"route","project_id":"project","slug":"coding","pool_id":"pool","models":["model"],"enabled":true,"revision_id":"revision","revision":1,"etag":"etag","published_at":null}},"providers":{},"routes":{}}`
	var snapshot Snapshot
	if err := json.Unmarshal([]byte(legacy), &snapshot); err != nil {
		t.Fatal(err)
	}
	digest, err := snapshot.Clone().Digest()
	want := sha256.Sum256([]byte(legacy))
	if err != nil || digest != hex.EncodeToString(want[:]) {
		t.Fatalf("legacy release digest changed: %s %v", digest, err)
	}
	if !snapshot.CodeRoutes["coding"].Translates() {
		t.Fatal("a release published with a per-pair flag must keep translating")
	}
}

func TestResearchAbsentPreservesLegacySnapshotDigest(t *testing.T) {
	// This is the canonical digest input written before research bindings
	// existed. Its field order and absent optional fields are persisted data.
	const legacy = `{"code_routes":{"coding":{"id":"route","project_id":"project","slug":"coding","pool_id":"pool","models":["model"],"enabled":true,"revision_id":"revision","revision":1,"etag":"etag","published_at":null}},"providers":{},"routes":{}}`
	var snapshot Snapshot
	if err := json.Unmarshal([]byte(legacy), &snapshot); err != nil {
		t.Fatal(err)
	}
	digest, err := snapshot.Digest()
	want := sha256.Sum256([]byte(legacy))
	if err != nil || digest != hex.EncodeToString(want[:]) {
		t.Fatalf("legacy release digest changed: %s %v", digest, err)
	}
}

func TestResearchSnapshotCloneOwnsBindingAndServices(t *testing.T) {
	tools := &code.ResearchTools{AccountID: "account", Services: []string{"search", "reader"}}
	input := &Snapshot{CodeRoutes: map[string]code.Route{"coding": {Tools: tools}}}
	frozen := input.Clone()
	before, err := frozen.Digest()
	if err != nil {
		t.Fatal(err)
	}
	tools.AccountID = "replacement"
	tools.Services[0] = "zread"
	after, err := frozen.Digest()
	if err != nil || after != before || frozen.CodeRoutes["coding"].Tools.AccountID != "account" || frozen.CodeRoutes["coding"].Tools.Services[0] != "search" {
		t.Fatalf("caller mutated frozen research binding: %+v %v", frozen.CodeRoutes["coding"].Tools, err)
	}
}

func TestPublishedCodexIdentityFreezesSeparatePolicy(t *testing.T) {
	input := &Snapshot{CodeRoutes: map[string]code.Route{"coding": {CodexCLIIdentity: true}}}
	frozen := input.Clone()
	adapter, _ := codeadapter.Lookup(code.AdapterCodex)
	if adapter.CompatibilityOriginator(frozen.CodeRoutes["coding"]) == "" {
		t.Fatal("publication dropped explicit identity policy")
	}
	input.CodeRoutes["coding"] = code.Route{Translation: true}
	if adapter.CompatibilityOriginator(frozen.CodeRoutes["coding"]) == "" || adapter.CompatibilityOriginator(input.Clone().CodeRoutes["coding"]) != "" {
		t.Fatal("draft edit changed an existing publication or translation enabled identity")
	}
	enabled, err := frozen.Digest()
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := input.Clone().Digest()
	if err != nil || enabled == disabled {
		t.Fatal("new publication did not capture policy change", err)
	}
}

func TestPublishedMessagesPolicySelectsEligibleFrozenProviders(t *testing.T) {
	publishedAt := time.Date(2026, time.October, 30, 0, 0, 0, 0, time.UTC)
	snapshot := Snapshot{
		Generation: Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607", Ordinal: 1},
		CodeRoutes: map[string]code.Route{
			"native":      {ID: "native-route", ProjectID: "project", Slug: "native", PoolID: "pool", Models: []string{"gpt-fixture-model", "minimax-fixture-model", "gemini-fixture-model"}, Enabled: true, RevisionID: "native-revision", Revision: 1, PublishedAt: &publishedAt, ModelRewriting: true, Aliases: map[string]string{"client-messages": "minimax-fixture-model"}},
			"antigravity": {ID: "antigravity-route", ProjectID: "project", Slug: "antigravity", PoolID: "pool", Models: []string{"gemini-fixture-model", "minimax-fixture-model"}, Enabled: true, RevisionID: "antigravity-revision", Revision: 1, PublishedAt: &publishedAt, Translation: true},
			"translated":  {ID: "translated-route", ProjectID: "project", Slug: "translated", PoolID: "pool", Models: []string{"gpt-fixture-model", "minimax-fixture-model", "gemini-fixture-model"}, Enabled: true, RevisionID: "translated-revision", Revision: 1, PublishedAt: &publishedAt, Translation: true, ModelRewriting: true, Aliases: map[string]string{"client-stable": "gpt-fixture-model"}},
		},
		CodeConnections: map[string]Configuration{
			"native-revision:antigravity":      {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: antigravity.ProfileID}},
			"translated-revision:antigravity":  {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: antigravity.ProfileID}},
			"antigravity-revision:antigravity": {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: antigravity.ProfileID}},
			"antigravity-revision:a-native":    {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.OpenCodeGoProfile}},
			"native-revision:a-native":         {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.OpenCodeGoProfile}},
			"native-revision:b-codex":          {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
			"translated-revision:a-native":     {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.OpenCodeGoProfile}},
			"translated-revision:b-codex":      {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
			"translated-revision:wrong-auth":   {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "api_key", ProfileID: codex.ProfileID}},
			"other-revision:foreign-codex":     {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
		},
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var published Snapshot
	if err := json.Unmarshal(encoded, &published); err != nil {
		t.Fatal(err)
	}
	if err := published.Compile(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, slug, path, model string
		transport               codeadapter.Transport
		providers               []string
	}{
		{"chat-disabled-by-default", "native", "v1/chat/completions", "gpt-fixture-model", codeadapter.HTTP, nil},
		{"chat-published-opt-in", "translated", "v1/chat/completions", "gpt-fixture-model", codeadapter.HTTP, []string{"a-native", "b-codex"}},
		{"chat-translation-is-http-only", "translated", "v1/chat/completions", "gpt-fixture-model", codeadapter.WebSocket, nil},
		{"native-default-refuses-cross-protocol", "native", "v1/messages", "gpt-fixture-model", codeadapter.HTTP, nil},
		{"exact-alias-selects-target-protocol", "native", "v1/messages", "client-messages", codeadapter.HTTP, []string{"a-native"}},
		{"exact-alias-reaches-native-target", "translated", "v1/messages", "client-stable", codeadapter.HTTP, []string{"a-native", "b-codex"}},
		{"published-opt-in-reaches-codex", "translated", "v1/messages", "gpt-fixture-model", codeadapter.HTTP, []string{"a-native", "b-codex"}},
		{"native-messages-remains-reachable", "native", "v1/messages", "minimax-fixture-model", codeadapter.HTTP, []string{"a-native"}},
		{"native-codex-responses-remains-reachable", "native", "responses", "gpt-fixture-model", codeadapter.HTTP, []string{"b-codex"}},
		{"native-responses-path-selects-matching-account", "native", "v1/responses", "gpt-fixture-model", codeadapter.HTTP, []string{"a-native"}},
		{"opt-in-preserves-native-responses", "translated", "responses", "gpt-fixture-model", codeadapter.HTTP, []string{"a-native", "b-codex"}},
		{"messages-translation-is-http-only", "translated", "v1/messages", "gpt-fixture-model", codeadapter.WebSocket, nil},
		{"native-responses-keeps-websocket", "translated", "responses", "gpt-fixture-model", codeadapter.WebSocket, []string{"b-codex"}},
		{"antigravity-disabled-by-default", "native", "v1/chat/completions", "gemini-fixture-model", codeadapter.HTTP, []string{"a-native"}},
		{"chat-opt-in-includes-antigravity", "translated", "v1/chat/completions", "gemini-fixture-model", codeadapter.HTTP, []string{"a-native", "antigravity", "b-codex"}},
		{"published-antigravity-opt-in-reaches-chat", "antigravity", "v1/chat/completions", "gemini-fixture-model", codeadapter.HTTP, []string{"a-native", "antigravity"}},
		{"antigravity-opt-in-preserves-native-messages", "antigravity", "v1/messages", "minimax-fixture-model", codeadapter.HTTP, []string{"a-native"}},
		{"antigravity-refuses-websocket", "antigravity", "v1/chat/completions", "gemini-fixture-model", codeadapter.WebSocket, nil},
		{"unsupported-operation-remains-unserved", "translated", "unsupported-operation", "gpt-fixture-model", codeadapter.HTTP, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			route := published.CodeRoutes[test.slug]
			got := published.CodeModelProviders(route, test.path, test.model, test.transport)
			if !slices.Equal(got, test.providers) {
				t.Fatalf("published eligible providers %v, want %v", got, test.providers)
			}
		})
	}
	t.Run("unpublished-policy-cannot-expand-compiled-membership", func(t *testing.T) {
		draft := code.Route{RevisionID: published.CodeRoutes["native"].RevisionID, Translation: true}
		for _, path := range []string{"v1/messages", "v1/chat/completions"} {
			if got := published.CodeProviders(draft, path, codeadapter.HTTP); !slices.Equal(got, []string{"a-native"}) {
				t.Fatalf("unpublished policy changed compiled providers on %s, got %v", path, got)
			}
		}
	})
	if got := published.CodeProviders(published.CodeRoutes["translated"], "v1/messages", codeadapter.HTTP); !slices.Equal(got, []string{"a-native", "antigravity", "b-codex"}) {
		t.Fatalf("model filtering changed published path eligibility, got %v", got)
	}
	t.Run("returned-providers-cannot-change-published-routing", func(t *testing.T) {
		route := published.CodeRoutes["translated"]
		providers := published.CodeProviders(route, "v1/messages", codeadapter.HTTP)
		providers[0] = "replacement"
		if got := published.CodeModelProviders(route, "v1/messages", "client-stable", codeadapter.HTTP); !slices.Equal(got, []string{"a-native", "b-codex"}) {
			t.Fatalf("returned providers changed published routing: %v", got)
		}
	})
}

func TestExactAliasSnapshotFreezesPublishedModelMapping(t *testing.T) {
	aliases := map[string]string{"team-code": "native-model"}
	pools := map[string][]string{"team-code": {"native-model", "native-next"}}
	input := &Snapshot{CodeRoutes: map[string]code.Route{"coding": {Models: []string{"native-model", "native-next", "native-other"}, Aliases: aliases, ModelRewriting: true, ModelPools: pools}}}
	frozen := input.Clone()
	before, err := frozen.Digest()
	if err != nil {
		t.Fatal(err)
	}
	aliases["team-code"] = "native-next"
	pools["team-code"][1] = "native-other"
	after, err := frozen.Digest()
	if err != nil || after != before {
		t.Fatalf("draft alias edit changed frozen publication %s, %s, %v", before, after, err)
	}
	resolved, err := frozen.CodeRoutes["coding"].ResolveModel(code.Operation{Model: "team-code"})
	if err != nil || resolved.Model != "native-model" {
		t.Fatalf("frozen alias no longer resolves to published target %+v, %v", resolved, err)
	}
	operations, err := frozen.CodeRoutes["coding"].RecoveryModels(code.Operation{Model: "team-code"}, nil)
	if err != nil || len(operations) != 2 || operations[1].Model != "native-next" {
		t.Fatalf("draft pool edit changed frozen recovery %+v, %v", operations, err)
	}
}

func TestTranslationRouteHTTPAndWebSocketProviders(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                string
		translation         bool
		messages, responses []string
	}{
		{"native", false, []string{"claude"}, []string{"codex"}},
		{"translated", true, []string{"claude", "codex"}, []string{"claude", "codex"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			route := code.Route{ID: "route", Slug: "coding", ProjectID: "project", PoolID: "pool", RevisionID: "revision", Revision: 1, PublishedAt: new(time.Now()), Enabled: true, Models: []string{"model"}, Translation: test.translation}
			snapshot := Snapshot{
				Generation: Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607", Ordinal: 1},
				CodeRoutes: map[string]code.Route{route.Slug: route},
				CodeConnections: map[string]Configuration{
					"revision:codex":  {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
					"revision:claude": {Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: claude.ProfileID}},
				},
			}
			if err := snapshot.Compile(); err != nil {
				t.Fatal(err)
			}
			for _, want := range []struct {
				path      string
				transport codeadapter.Transport
				providers []string
			}{
				{"responses", codeadapter.HTTP, test.responses},
				{"v1/messages", codeadapter.HTTP, test.messages},
				{"responses", codeadapter.WebSocket, []string{"codex"}},
			} {
				if got := snapshot.CodeModelProviders(route, want.path, "model", want.transport); !slices.Equal(got, want.providers) {
					t.Errorf("%s transport %v providers = %v, want %v", want.path, want.transport, got, want.providers)
				}
			}
		})
	}
}
