package interaction

import (
	"errors"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func parseDoc(t *testing.T, raw string) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return doc
}

func TestCheckAssetResourcesGeminiAliasesAndNestedParts(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		format      wire.Format
		raw         string
		wantPointer string
		wantURI     string
	}{
		{
			name:        "systemInstruction fileData",
			format:      wire.Gemini,
			raw:         `{"systemInstruction":{"parts":[{"fileData":{"fileUri":"files/sys-camel"}}]},"contents":[]}`,
			wantPointer: "/systemInstruction/parts/0/fileData/fileUri",
			wantURI:     "files/sys-camel",
		},
		{
			name:        "system_instruction file_data",
			format:      wire.GeminiStream,
			raw:         `{"system_instruction":{"parts":[{"file_data":{"file_uri":"gs://bucket/sys.pdf"}}]},"contents":[]}`,
			wantPointer: "/system_instruction/parts/0/file_data/file_uri",
			wantURI:     "gs://bucket/sys.pdf",
		},
		{
			name:        "contents snake_case file_data",
			format:      wire.Gemini,
			raw:         `{"contents":[{"role":"user","parts":[{"file_data":{"file_uri":"files/123"}}]}]}`,
			wantPointer: "/contents/0/parts/0/file_data/file_uri",
			wantURI:     "files/123",
		},
		{
			name:        "nested functionResponse.parts",
			format:      wire.Gemini,
			raw:         `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"fn","parts":[{"fileData":{"fileUri":"files/nested-camel"}}]}}]}]}`,
			wantPointer: "/contents/0/parts/0/functionResponse/parts/0/fileData/fileUri",
			wantURI:     "files/nested-camel",
		},
		{
			name:        "nested function_response.parts",
			format:      wire.GeminiStream,
			raw:         `{"contents":[{"role":"user","parts":[{"function_response":{"name":"fn","parts":[{"file_data":{"file_uri":"s3://bucket/nested.bin"}}]}}]}]}`,
			wantPointer: "/contents/0/parts/0/function_response/parts/0/file_data/file_uri",
			wantURI:     "s3://bucket/nested.bin",
		},
		{
			name:        "malformed URI fails closed",
			format:      wire.Gemini,
			raw:         `{"contents":[{"role":"user","parts":[{"file_data":{"file_uri":"://bad"}}]}]}`,
			wantPointer: "/contents/0/parts/0/file_data/file_uri",
			wantURI:     "://bad",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := parseDoc(t, tc.raw)

			err := checkAssetResources(doc, tc.format, nil)
			var incompat *oif.Incompatibility
			if !errors.As(err, &incompat) || incompat.Code != "resource_affinity" || incompat.Field != tc.wantPointer {
				t.Fatalf("unresolved checkAssetResources error = %v, want resource_affinity at %q", err, tc.wantPointer)
			}

			resolved := map[string]string{tc.wantPointer: tc.wantURI}
			if err := checkAssetResources(doc, tc.format, resolved); err != nil {
				t.Fatalf("resolved checkAssetResources error = %v, want nil", err)
			}
		})
	}

	t.Run("public https URI does not require resolution", func(t *testing.T) {
		t.Parallel()
		doc := parseDoc(t, `{"system_instruction":{"parts":[{"file_data":{"file_uri":"https://example.com/public.png"}}]},"contents":[]}`)
		if err := checkAssetResources(doc, wire.Gemini, nil); err != nil {
			t.Fatalf("checkAssetResources(public URL) = %v, want nil", err)
		}
	})
}

func TestInspectStateReferencesSnakeCaseCachedContent(t *testing.T) {
	t.Parallel()

	serving := oif.ServingIdentity{ProviderID: "p1", RevisionID: "r1", Model: "gemini-2.5-pro"}
	doc := parseDoc(t, `{"cached_content":"cachedContents/up-1","contents":[]}`)

	t.Run("missing serving authority rejected at /cached_content", func(t *testing.T) {
		t.Parallel()
		_, err := applyStateObligations(doc, wire.Gemini, Context{AllowProviderState: true}, oif.Obligations{})
		var incompat *oif.Incompatibility
		if !errors.As(err, &incompat) || incompat.Code != "resource_affinity" || incompat.Field != "/cached_content" {
			t.Fatalf("err = %v, want resource_affinity at /cached_content", err)
		}
	})

	t.Run("unauthorized caller rejected", func(t *testing.T) {
		t.Parallel()
		_, err := applyStateObligations(doc, wire.Gemini, Context{
			AllowProviderState: false,
			RequiredServing:    &serving,
			ResolvedResources:  map[string]string{"/cached_content": "cachedContents/up-1"},
		}, oif.Obligations{})
		var incompat *oif.Incompatibility
		if !errors.As(err, &incompat) || incompat.Requirement != "provider_state_authorization" {
			t.Fatalf("err = %v, want provider_state_authorization", err)
		}
	})

	t.Run("unresolved cached_content rejected", func(t *testing.T) {
		t.Parallel()
		_, err := applyStateObligations(doc, wire.Gemini, Context{
			AllowProviderState: true,
			RequiredServing:    &serving,
			ResolvedResources:  map[string]string{"/cachedContent": "cachedContents/up-1"},
		}, oif.Obligations{})
		var incompat *oif.Incompatibility
		if !errors.As(err, &incompat) || incompat.Requirement != "historical_resource_contract" {
			t.Fatalf("err = %v, want historical_resource_contract", err)
		}
	})

	t.Run("resolved cached_content admitted with resource_read", func(t *testing.T) {
		t.Parallel()
		obligations, err := applyStateObligations(doc, wire.GeminiStream, Context{
			AllowProviderState: true,
			RequiredServing:    &serving,
			ResolvedResources:  map[string]string{"/cached_content": "cachedContents/up-1"},
		}, oif.Obligations{})
		if err != nil {
			t.Fatalf("applyStateObligations error = %v", err)
		}
		if !slices.Contains(obligations.Effects, "resource_read") {
			t.Fatalf("effects = %v, want resource_read", obligations.Effects)
		}
	})

	t.Run("mixed camelCase and snake_case requires both resolved", func(t *testing.T) {
		t.Parallel()
		mixed := parseDoc(t, `{"cachedContent":"cachedContents/a","cached_content":"cachedContents/b","contents":[]}`)
		_, err := applyStateObligations(mixed, wire.Gemini, Context{
			AllowProviderState: true,
			RequiredServing:    &serving,
			ResolvedResources:  map[string]string{"/cachedContent": "cachedContents/a"},
		}, oif.Obligations{})
		var incompat *oif.Incompatibility
		if !errors.As(err, &incompat) || incompat.Requirement != "historical_resource_contract" {
			t.Fatalf("err = %v, want historical_resource_contract when secondary alias is unresolved", err)
		}
	})
}

func TestGeminiClientToolsAndHistorySnakeCaseAndStream(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		format wire.Format
		raw    string
	}{
		{
			name:   "function_declarations on Gemini",
			format: wire.Gemini,
			raw:    `{"tools":[{"function_declarations":[{"name":"lookup"}]}],"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		{
			name:   "function_declarations on GeminiStream",
			format: wire.GeminiStream,
			raw:    `{"tools":[{"function_declarations":[{"name":"lookup"}]}],"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		{
			name:   "functionDeclarations on GeminiStream",
			format: wire.GeminiStream,
			raw:    `{"tools":[{"functionDeclarations":[{"name":"lookup"}]}],"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		{
			name:   "function_response tool history",
			format: wire.Gemini,
			raw:    `{"contents":[{"role":"user","parts":[{"function_response":{"name":"lookup","response":{"ok":true}}}]}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := parseDoc(t, tc.raw)
			obligations, err := applyStateObligations(doc, tc.format, Context{}, oif.Obligations{})
			if err != nil {
				t.Fatalf("applyStateObligations error = %v", err)
			}
			if !slices.Contains(obligations.Effects, "client_tool_call") {
				t.Fatalf("effects = %v, want client_tool_call", obligations.Effects)
			}
		})
	}
}
