package connectors

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestCompileProfileRejectsInvalidConfigs(t *testing.T) {
	t.Parallel()

	tooManyHeaders := make(map[string]string, 17)
	for i := range 17 {
		tooManyHeaders[fmt.Sprintf("X-Custom-%d", i)] = "ok"
	}
	tooManyBindings := make(map[string]Binding, 2001)
	for i := range 2001 {
		tooManyBindings[fmt.Sprintf("model-%d", i)] = Binding{Model: fmt.Sprintf("up-%d", i)}
	}

	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "plugin_options_without_plugin",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision, PluginOptions: map[string]string{"k": "v"}},
		},
		{
			name: "unknown_profile",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "nonexistent", ProfileRevision: ProfileRevision},
		},
		{
			name: "unsupported_auth_mode",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthADC, ProfileID: "openai-chat", ProfileRevision: ProfileRevision},
		},
		{
			name: "disallowed_retrieval_defaults",
			cfg: Config{
				Kind: KindBedrock, AuthMode: AuthStatic, ProfileID: "bedrock-knowledge-bases", ProfileRevision: ProfileRevision,
				OperationDefaults: map[string]DefaultSet{"retrieval": {Dialect: "bedrock-knowledge-bases"}},
			},
		},
		{
			name: "disallowed_lifecycle_defaults",
			cfg: Config{
				Kind: KindGemini, AuthMode: AuthAPIKey, ProfileID: "gemini-interactions", ProfileRevision: ProfileRevision,
				OperationDefaults: map[string]DefaultSet{"generation": {Dialect: "gemini-interactions"}},
			},
		},
		{
			name: "too_many_semantic_headers",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision, SemanticHeaders: tooManyHeaders},
		},
		{
			name: "reserved_semantic_header",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision, SemanticHeaders: map[string]string{"Host": "evil.example"}},
		},
		{
			name: "semantic_header_collides_with_credential_header",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthHeaders, ProfileID: "openai-chat", ProfileRevision: ProfileRevision, SemanticHeaders: map[string]string{"X-Token": "a"}, CredentialHeaders: []string{"x-token"}},
		},
		{
			name: "malformed_query_setting",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision, QuerySettings: map[string]string{"bad\nkey": "v"}},
		},
		{
			name: "credential_header_collides_with_profile_semantic_header",
			cfg:  Config{Kind: KindAnthropic, AuthMode: AuthHeaders, ProfileID: "anthropic-messages", ProfileRevision: ProfileRevision, CredentialHeaders: []string{"anthropic-beta"}},
		},
		{
			name: "default_set_wrong_dialect",
			cfg: Config{
				Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision,
				OperationDefaults: map[string]DefaultSet{"generation": {Dialect: "openai-responses", Values: map[string]json.RawMessage{"temperature": json.RawMessage(`0.5`)}}},
			},
		},
		{
			name: "conflicting_chat_limit_controls",
			cfg: Config{
				Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision,
				OperationDefaults: map[string]DefaultSet{"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{"max_tokens": json.RawMessage(`100`), "max_completion_tokens": json.RawMessage(`200`)}}},
			},
		},
		{
			name: "too_many_bindings",
			cfg:  Config{Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision, Bindings: tooManyBindings},
		},
		{
			name: "binding_both_model_and_deployment",
			cfg: Config{
				Kind: KindAzureOpenAI, AuthMode: AuthAPIKey, ProfileID: "azure-legacy-chat", ProfileRevision: ProfileRevision,
				Bindings: map[string]Binding{"gpt-4o": {Model: "gpt-4o", Deployment: "dep-1"}},
			},
		},
		{
			name: "deployment_binding_non_azure",
			cfg: Config{
				Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision,
				Bindings: map[string]Binding{"gpt-4o": {Deployment: "dep-1"}},
			},
		},
		{
			name: "binding_collides_with_model_metadata_deployment",
			cfg: Config{
				Kind: KindAzureOpenAI, AuthMode: AuthAPIKey, ProfileID: "azure-legacy-chat", ProfileRevision: ProfileRevision,
				Bindings: map[string]Binding{"gpt-4o": {Deployment: "dep-1"}},
				Models:   map[string]json.RawMessage{"gpt-4o": json.RawMessage(`{"deployment":"dep-2"}`)},
			},
		},
		{
			name: "cross_scope_native_option_collision",
			cfg: Config{
				Kind: KindOpenAI, AuthMode: AuthAPIKey, ProfileID: "openai-chat", ProfileRevision: ProfileRevision,
				OperationDefaults: map[string]DefaultSet{"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{"temperature": json.RawMessage(`0.5`)}}},
				Bindings: map[string]Binding{"gpt-4o": {Defaults: map[string]DefaultSet{
					"generation": {Dialect: "openai-chat", NativeOptions: map[string]json.RawMessage{"temperature": json.RawMessage(`0.2`)}},
				}}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantErr := tc.cfg.ValidateProfile()
			if wantErr == nil {
				t.Fatal("expected ValidateProfile to fail")
			}
			compiled, gotErr := tc.cfg.CompileProfile()
			if gotErr == nil {
				t.Fatalf("expected CompileProfile to fail with %q, got nil", wantErr.Error())
			}
			if compiled != nil {
				t.Fatal("expected nil CompiledProfile on error")
			}
			if gotErr.Error() != wantErr.Error() {
				t.Fatalf("error mismatch: CompileProfile=%q, ValidateProfile=%q", gotErr.Error(), wantErr.Error())
			}
		})
	}
}

func TestCompiledProfileLookupParityAndImmutability(t *testing.T) {
	t.Parallel()

	t.Run("openai_defaults_models_reasoning_and_immutability", func(t *testing.T) {
		t.Parallel()
		uncompiled := Config{
			Kind:            KindOpenAI,
			AuthMode:        AuthAPIKey,
			ProfileID:       "openai-chat",
			ProfileRevision: ProfileRevision,
			Endpoint:        "https://api.openai.com/v1",
			VendorID:        "openai",
			SemanticHeaders: map[string]string{"Openai-Beta": "assistants=v2"},
			QuerySettings:   map[string]string{"trace": "1"},
			OperationDefaults: map[string]DefaultSet{
				"generation": {
					Dialect: "openai-chat",
					Values: map[string]json.RawMessage{
						"temperature": json.RawMessage(`0.7`),
						"max_tokens":  json.RawMessage(`1024`),
					},
					NativeOptions: map[string]json.RawMessage{
						"vendor_flag": json.RawMessage(`true`),
					},
				},
			},
			Bindings: map[string]Binding{
				"chat-override": {
					Model: "gpt-4.1-mini",
					Defaults: map[string]DefaultSet{
						"generation": {
							Dialect: "openai-chat",
							Values: map[string]json.RawMessage{
								"max_completion_tokens": json.RawMessage(`2048`),
							},
						},
					},
				},
				"chat-no-defaults": {
					Model: "gpt-4.1",
				},
			},
			Models: map[string]json.RawMessage{
				"chat-override": json.RawMessage(`{"supported_parameters":["temperature","reasoning_effort"]}`),
				"plain-model":   json.RawMessage(`{"supported_parameters":["temperature"],"deployment":"plain-dep"}`),
				"malformed":     json.RawMessage(`{invalid`),
			},
		}

		compiledProfile, err := uncompiled.CompileProfile()
		if err != nil {
			t.Fatalf("CompileProfile failed: %v", err)
		}
		compiled := uncompiled.WithCompiledProfile(compiledProfile)

		// DefaultsFor parity across provider-only, binding-override, and empty operations.
		for _, tc := range []struct{ op, model string }{
			{"generation", "chat-override"},
			{"generation", "chat-no-defaults"},
			{"generation", "plain-model"},
			{"generation", "unlisted-model"},
			{"embeddings", "chat-override"},
		} {
			wantVals, wantProv, wantErr := uncompiled.DefaultsFor(tc.op, tc.model)
			gotVals, gotProv, gotErr := compiled.DefaultsFor(tc.op, tc.model)
			if (gotErr == nil) != (wantErr == nil) {
				t.Fatalf("DefaultsFor(%q,%q) err mismatch: got=%v want=%v", tc.op, tc.model, gotErr, wantErr)
			}
			if !reflect.DeepEqual(gotVals, wantVals) {
				t.Fatalf("DefaultsFor(%q,%q) values mismatch: got=%v want=%v", tc.op, tc.model, gotVals, wantVals)
			}
			if !reflect.DeepEqual(gotProv, wantProv) {
				t.Fatalf("DefaultsFor(%q,%q) provenance mismatch: got=%v want=%v", tc.op, tc.model, gotProv, wantProv)
			}
		}

		// Immutability: mutating returned defaults map, raw JSON bytes, and provenance slice must not leak.
		gotVals, gotProv, err := compiled.DefaultsFor("generation", "chat-override")
		if err != nil {
			t.Fatal(err)
		}
		gotVals["temperature"][0] = '9'
		gotVals["injected"] = json.RawMessage(`1`)
		gotProv[0].Source = "mutated"

		freshVals, freshProv, err := compiled.DefaultsFor("generation", "chat-override")
		if err != nil {
			t.Fatal(err)
		}
		if string(freshVals["temperature"]) != "0.7" {
			t.Fatalf("mutating returned json.RawMessage leaked into CompiledProfile: %s", string(freshVals["temperature"]))
		}
		if _, leaked := freshVals["injected"]; leaked {
			t.Fatal("mutating returned defaults map leaked into CompiledProfile")
		}
		if freshProv[0].Source == "mutated" {
			t.Fatal("mutating returned provenance slice leaked into CompiledProfile")
		}

		// Model & SupportsReasoningSummary parity.
		for _, model := range []string{"chat-override", "chat-no-defaults", "plain-model", "malformed", "unlisted"} {
			if got, want := compiled.Model(model), uncompiled.Model(model); got != want {
				t.Fatalf("Model(%q): got=%q want=%q", model, got, want)
			}
			if got, want := compiled.SupportsReasoningSummary(model), uncompiled.SupportsReasoningSummary(model); got != want {
				t.Fatalf("SupportsReasoningSummary(%q): got=%v want=%v", model, got, want)
			}
		}

		// Endpoints.URL parity.
		wantURL, wantURLErr := (Endpoints{}).URL(uncompiled, wire.Chat, "chat-override", false)
		gotURL, gotURLErr := (Endpoints{}).URL(compiled, wire.Chat, "chat-override", false)
		if gotURLErr != nil || wantURLErr != nil || gotURL != wantURL {
			t.Fatalf("URL mismatch: got=(%q,%v) want=(%q,%v)", gotURL, gotURLErr, wantURL, wantURLErr)
		}

		// ApplySemantic parity.
		req1, _ := http.NewRequest(http.MethodPost, gotURL, nil)
		req2, _ := http.NewRequest(http.MethodPost, wantURL, nil)
		if err := compiled.ApplySemantic(req1); err != nil {
			t.Fatalf("compiled ApplySemantic failed: %v", err)
		}
		if err := uncompiled.ApplySemantic(req2); err != nil {
			t.Fatalf("uncompiled ApplySemantic failed: %v", err)
		}
		if !reflect.DeepEqual(req1.Header, req2.Header) || req1.URL.String() != req2.URL.String() {
			t.Fatalf("ApplySemantic mismatch: got=(%v, %s) want=(%v, %s)", req1.Header, req1.URL, req2.Header, req2.URL)
		}

		// Clone must clear compiled so invalid mutations are caught on revalidation.
		cloned := compiled.Clone()
		if cloned.compiled != nil {
			t.Fatal("Config.Clone retained compiled profile pointer")
		}
		cloned.SemanticHeaders["Host"] = "evil.example"
		if err := cloned.ValidateProfile(); err == nil {
			t.Fatal("mutated cloned config bypassed ValidateProfile")
		}

		// Regression guard: corrupt raw maps on compiled config to prove lookups read compiled indexes without fallback.
		corrupted := compiled
		corrupted.Bindings = nil
		corrupted.OperationDefaults = nil
		corrupted.Models = map[string]json.RawMessage{"chat-override": json.RawMessage(`{corrupt`)}
		if got := corrupted.Model("chat-override"); got != "gpt-4.1-mini" {
			t.Fatalf("compiled Model fell back to raw Bindings/Models: got=%q", got)
		}
		if !corrupted.SupportsReasoningSummary("chat-override") {
			t.Fatal("compiled SupportsReasoningSummary fell back to raw Models")
		}
		vals, _, err := corrupted.DefaultsFor("generation", "chat-override")
		if err != nil || string(vals["max_completion_tokens"]) != "2048" {
			t.Fatalf("compiled DefaultsFor fell back to raw OperationDefaults/Bindings: vals=%v err=%v", vals, err)
		}
	})

	t.Run("azure_deployments_parity", func(t *testing.T) {
		t.Parallel()
		uncompiled := Config{
			Kind:            KindAzureOpenAI,
			AuthMode:        AuthAPIKey,
			ProfileID:       "azure-legacy-chat",
			ProfileRevision: ProfileRevision,
			Endpoint:        "https://example.openai.azure.com",
			Deployment:      "default-dep",
			APIVersion:      "2024-10-21",
			Bindings: map[string]Binding{
				"bound-model": {Deployment: "bound-dep"},
			},
			Models: map[string]json.RawMessage{
				"meta-model": json.RawMessage(`{"deployment":"meta-dep"}`),
			},
		}
		cp, err := uncompiled.CompileProfile()
		if err != nil {
			t.Fatalf("CompileProfile failed: %v", err)
		}
		compiled := uncompiled.WithCompiledProfile(cp)

		for _, model := range []string{"default-dep", "bound-model", "meta-model", "missing-model"} {
			wantURL, wantErr := (Endpoints{}).URL(uncompiled, wire.Chat, model, false)
			gotURL, gotErr := (Endpoints{}).URL(compiled, wire.Chat, model, false)
			if (gotErr == nil) != (wantErr == nil) || (gotErr != nil && gotErr.Error() != wantErr.Error()) || gotURL != wantURL {
				t.Fatalf("Azure URL(%q) mismatch: got=(%q,%v) want=(%q,%v)", model, gotURL, gotErr, wantURL, wantErr)
			}
		}
	})
}

func TestWithSemanticHeaderAndTransformedCallerHeaders(t *testing.T) {
	t.Parallel()

	base := benchmarkConfig(1000)
	base.Kind = KindAnthropic
	base.ProfileID = "anthropic-messages"
	base.Endpoint = "https://api.anthropic.com/v1"
	base.VendorID = "anthropic"
	base.AuthMode = AuthHeaders
	base.CredentialHeaders = []string{"X-Api-Key"}
	base.SemanticHeaders = map[string]string{"Anthropic-Beta": "prompt-caching-2024-07-31"}
	base.OperationDefaults = map[string]DefaultSet{
		"generation": {
			Dialect: "anthropic-messages",
			Values:  map[string]json.RawMessage{"max_tokens": json.RawMessage(`1024`)},
		},
	}
	for name, b := range base.Bindings {
		b.Defaults = map[string]DefaultSet{
			"generation": {
				Dialect: "anthropic-messages",
				Values:  map[string]json.RawMessage{"temperature": json.RawMessage(`0.5`)},
			},
		}
		base.Bindings[name] = b
	}

	cp, err := base.CompileProfile()
	if err != nil {
		t.Fatalf("CompileProfile failed: %v", err)
	}
	compiled := base.WithCompiledProfile(cp)

	// Valid caller header merge via WithTransformedCallerHeaders preserves compiled profile.
	callerHeaders := http.Header{"Anthropic-Beta": []string{"interleaved-thinking-2025-05-14"}}
	merged := compiled.WithTransformedCallerHeaders(wire.Anthropic, wire.Anthropic, callerHeaders)
	if merged.compiled != cp {
		t.Fatal("valid WithTransformedCallerHeaders did not preserve CompiledProfile pointer")
	}
	if err := merged.ValidateProfile(); err != nil {
		t.Fatalf("merged ValidateProfile failed: %v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
	if err := merged.ApplySemantic(req); err != nil {
		t.Fatalf("merged ApplySemantic failed: %v", err)
	}
	if got := req.Header.Get("Anthropic-Beta"); got != "prompt-caching-2024-07-31,interleaved-thinking-2025-05-14" {
		t.Fatalf("merged Anthropic-Beta = %q", got)
	}
	if got := req.Header.Get("Anthropic-Version"); got != anthropicMessagesRevision {
		t.Fatalf("Anthropic-Version = %q", got)
	}

	t.Run("bedrock_anthropic_invoke_parity", func(t *testing.T) {
		t.Parallel()
		bedrockBase := Config{
			Kind:            KindBedrock,
			VendorID:        "anthropic",
			AuthMode:        AuthStatic,
			ProfileID:       "bedrock-anthropic-invoke",
			ProfileRevision: ProfileRevision,
			CloudRegion:     "us-east-1",
			Endpoint:        "https://bedrock-runtime.us-east-1.amazonaws.com",
			SemanticHeaders: map[string]string{"Anthropic-Beta": "prompt-caching-2024-07-31"},
		}
		bedrockCP, err := bedrockBase.CompileProfile()
		if err != nil {
			t.Fatalf("CompileProfile failed: %v", err)
		}
		bedrockCompiled := bedrockBase.WithCompiledProfile(bedrockCP)
		if !bedrockBase.TakesAnthropicBeta() || !bedrockCompiled.TakesAnthropicBeta() {
			t.Fatalf("TakesAnthropicBeta parity failed: uncompiled=%v compiled=%v", bedrockBase.TakesAnthropicBeta(), bedrockCompiled.TakesAnthropicBeta())
		}

		caller := http.Header{"Anthropic-Beta": []string{"interleaved-thinking-2025-05-14"}}
		mergedUncompiled := bedrockBase.WithTransformedCallerHeaders(wire.Anthropic, wire.Anthropic, caller)
		mergedCompiled := bedrockCompiled.WithTransformedCallerHeaders(wire.Anthropic, wire.Anthropic, caller)
		if mergedCompiled.compiled != bedrockCP {
			t.Fatal("valid WithTransformedCallerHeaders did not preserve CompiledProfile pointer for bedrock-anthropic-invoke")
		}

		reqUncompiled, _ := http.NewRequest(http.MethodPost, "https://bedrock-runtime.us-east-1.amazonaws.com/model/claude/invoke", nil)
		reqCompiled, _ := http.NewRequest(http.MethodPost, "https://bedrock-runtime.us-east-1.amazonaws.com/model/claude/invoke", nil)
		if err := mergedUncompiled.ApplySemantic(reqUncompiled); err != nil {
			t.Fatalf("uncompiled ApplySemantic failed: %v", err)
		}
		if err := mergedCompiled.ApplySemantic(reqCompiled); err != nil {
			t.Fatalf("compiled ApplySemantic failed: %v", err)
		}
		if reqUncompiled.Header.Get("Anthropic-Beta") != "" || reqCompiled.Header.Get("Anthropic-Beta") != "" {
			t.Fatalf("bedrock-anthropic-invoke leaked Anthropic-Beta HTTP header: uncompiled=%q compiled=%q", reqUncompiled.Header.Get("Anthropic-Beta"), reqCompiled.Header.Get("Anthropic-Beta"))
		}
		if !reflect.DeepEqual(reqCompiled.Header, reqUncompiled.Header) {
			t.Fatalf("ApplySemantic header mismatch: compiled=%v uncompiled=%v", reqCompiled.Header, reqUncompiled.Header)
		}

		doc, err := oif.ParseJSON([]byte(`{"model":"claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		wrappedUncompiled, changedU, errU := mergedUncompiled.WrapDocument(doc, wire.Anthropic)
		wrappedCompiled, changedC, errC := mergedCompiled.WrapDocument(doc, wire.Anthropic)
		if errU != nil || errC != nil || !changedU || !changedC {
			t.Fatalf("WrapDocument parity failed: uncompiled=(%v,%v) compiled=(%v,%v)", changedU, errU, changedC, errC)
		}
		if wrappedCompiled.Raw() != wrappedUncompiled.Raw() {
			t.Fatalf("WrapDocument body mismatch:\ncompiled:   %s\nuncompiled: %s", wrappedCompiled.Raw(), wrappedUncompiled.Raw())
		}
	})

	// Invalid header cases must be rejected with exact error parity.
	invalidCases := []struct {
		name  string
		key   string
		value string
	}{
		{name: "reserved_header", key: "Host", value: "evil.example"},
		{name: "malformed_value", key: "X-Custom", value: "bad\r\nvalue"},
		{name: "oversized_value", key: "X-Custom", value: strings.Repeat("a", 2049)},
		{name: "credential_header_conflict", key: "x-api-key", value: "override"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			uncompiledNext := base.WithSemanticHeader(tc.key, tc.value)
			compiledNext := compiled.WithSemanticHeader(tc.key, tc.value)
			wantErr := uncompiledNext.ValidateProfile()
			gotErr := compiledNext.ValidateProfile()
			if wantErr == nil || gotErr == nil {
				t.Fatalf("expected error: got=%v want=%v", gotErr, wantErr)
			}
			if gotErr.Error() != wantErr.Error() {
				t.Fatalf("error mismatch: got=%q want=%q", gotErr.Error(), wantErr.Error())
			}
			r, _ := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
			if applyErr := compiledNext.ApplySemantic(r); applyErr == nil || applyErr.Error() != wantErr.Error() {
				t.Fatalf("ApplySemantic error mismatch: got=%v want=%v", applyErr, wantErr)
			}
		})
	}

	// Exceeding 16 semantic headers must be rejected with exact error parity.
	curUncompiled := base
	curCompiled := compiled
	for i := range 16 {
		k := fmt.Sprintf("X-Extra-%d", i)
		curUncompiled = curUncompiled.WithSemanticHeader(k, "v")
		curCompiled = curCompiled.WithSemanticHeader(k, "v")
	}
	wantLimitErr := curUncompiled.ValidateProfile()
	gotLimitErr := curCompiled.ValidateProfile()
	if wantLimitErr == nil || gotLimitErr == nil || gotLimitErr.Error() != wantLimitErr.Error() {
		t.Fatalf("header limit error mismatch: got=%v want=%v", gotLimitErr, wantLimitErr)
	}

	// Overwriting an invalid header with a valid value recovers cleanly.
	broken := compiled.WithSemanticHeader("X-Custom", "bad\r\nvalue")
	if broken.ValidateProfile() == nil {
		t.Fatal("expected broken header config to fail ValidateProfile")
	}
	fixed := broken.WithSemanticHeader("X-Custom", "good-value")
	if err := fixed.ValidateProfile(); err != nil {
		t.Fatalf("expected fixed header config to pass ValidateProfile, got %v", err)
	}
}

func benchmarkConfig(numBindings int) Config {
	bindings := make(map[string]Binding, numBindings)
	models := make(map[string]json.RawMessage, numBindings)
	for i := range numBindings {
		name := fmt.Sprintf("model-%04d", i)
		bindings[name] = Binding{
			Model: fmt.Sprintf("upstream-model-%04d", i),
			Defaults: map[string]DefaultSet{
				"generation": {
					Dialect: "openai-chat",
					Values: map[string]json.RawMessage{
						"temperature": json.RawMessage(`0.7`),
						"max_tokens":  json.RawMessage(`1024`),
					},
				},
			},
		}
		models[name] = json.RawMessage(`{"supported_parameters":["temperature","reasoning_effort"]}`)
	}
	return Config{
		Kind:            KindOpenAI,
		AuthMode:        AuthAPIKey,
		ProfileID:       "openai-chat",
		ProfileRevision: ProfileRevision,
		Endpoint:        "https://api.openai.com/v1",
		VendorID:        "openai",
		SemanticHeaders: map[string]string{"Openai-Beta": "assistants=v2"},
		OperationDefaults: map[string]DefaultSet{
			"generation": {
				Dialect: "openai-chat",
				Values:  map[string]json.RawMessage{"top_p": json.RawMessage(`0.9`)},
			},
		},
		Bindings: bindings,
		Models:   models,
	}
}

func runAttemptSequence(cfg Config, model string, req *http.Request) error {
	if err := cfg.ValidateProfile(); err != nil {
		return err
	}
	if _, _, err := cfg.DefaultsFor("generation", model); err != nil {
		return err
	}
	_ = cfg.Model(model)
	_ = cfg.SupportsReasoningSummary(model)
	if _, err := (Endpoints{}).URL(cfg, wire.Chat, model, false); err != nil {
		return err
	}
	return cfg.ApplySemantic(req)
}

func BenchmarkRevalidationPerAttempt(b *testing.B) {
	for _, n := range []int{0, 50, 250, 1000} {
		b.Run(fmt.Sprintf("bindings=%d", n), func(b *testing.B) {
			cfg := benchmarkConfig(n)
			compiled, err := cfg.CompileProfile()
			if err != nil {
				b.Fatalf("CompileProfile: %v", err)
			}
			cfg = cfg.WithCompiledProfile(compiled)
			model := "gpt-4o"
			if n > 0 {
				model = "model-0000"
			}
			req, err := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/chat/completions", nil)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := runAttemptSequence(cfg, model, req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestRevalidationPerAttemptAllocsBounded(t *testing.T) {
	measure := func(n int) float64 {
		cfg := benchmarkConfig(n)
		compiled, err := cfg.CompileProfile()
		if err != nil {
			t.Fatalf("CompileProfile(%d): %v", n, err)
		}
		cfg = cfg.WithCompiledProfile(compiled)
		req, err := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/chat/completions", nil)
		if err != nil {
			t.Fatal(err)
		}
		// Warm up header map entry so benchmark measures steady-state request allocations.
		if err := runAttemptSequence(cfg, "model-0000", req); err != nil {
			t.Fatal(err)
		}
		return testing.AllocsPerRun(50, func() {
			if err := runAttemptSequence(cfg, "model-0000", req); err != nil {
				t.Fatal(err)
			}
		})
	}

	allocs50 := measure(50)
	allocs1000 := measure(1000)
	if allocs50 > 20 || allocs1000 > 20 {
		t.Fatalf("per-attempt allocations not bounded: 50 bindings=%.1f, 1000 bindings=%.1f (want <= 20)", allocs50, allocs1000)
	}
	if allocs1000 != allocs50 {
		t.Fatalf("per-attempt allocations grew with binding count: 50 bindings=%.1f, 1000 bindings=%.1f", allocs50, allocs1000)
	}
}

func TestCompiledProfileErrorFormatParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cfg     Config
		headers http.Header
		body    string
	}{
		{
			name:    "sagemaker",
			cfg:     Config{Kind: KindSageMaker, AuthMode: AuthStatic, ProfileID: "sagemaker-openai-chat", ProfileRevision: ProfileRevision},
			headers: http.Header{"X-Amzn-Errortype": {"ThrottlingException"}},
			body:    `{"message":"Rate exceeded"}`,
		},
		{
			name: "cohere_profile_fallback",
			cfg:  Config{Kind: KindOpenAICompatible, AuthMode: AuthAPIKey, ProfileID: "cohere-v2", ProfileRevision: ProfileRevision},
			body: `{"id":"req-1","message":"invalid token"}`,
		},
		{
			name: "mistral_vendor",
			cfg:  Config{Kind: KindOpenAICompatible, AuthMode: AuthAPIKey, ProfileID: "compatible-chat", ProfileRevision: ProfileRevision, VendorID: "mistral"},
			body: `{"object":"error","message":"too long","type":"invalid_request_error","code":"context_length_exceeded"}`,
		},
		{
			name: "voyage_profile_fallback",
			cfg:  Config{Kind: KindOpenAICompatible, AuthMode: AuthAPIKey, ProfileID: "voyage-embeddings", ProfileRevision: ProfileRevision},
			body: `{"detail":"Invalid API key"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp, err := tc.cfg.CompileProfile()
			if err != nil {
				t.Fatalf("CompileProfile() error = %v", err)
			}
			compiled := tc.cfg.WithCompiledProfile(cp)
			if compiled.compiled.errorFormat == "" {
				t.Fatalf("expected non-empty pre-indexed errorFormat for %s", tc.name)
			}
			wantStatus, wantErr := tc.cfg.Rejection(http.StatusBadRequest, tc.headers, []byte(tc.body))
			gotStatus, gotErr := compiled.Rejection(http.StatusBadRequest, tc.headers, []byte(tc.body))
			if gotStatus != wantStatus || !reflect.DeepEqual(gotErr, wantErr) {
				t.Fatalf("compiled Rejection = (%d, %+v), want (%d, %+v)", gotStatus, gotErr, wantStatus, wantErr)
			}
		})
	}
}
