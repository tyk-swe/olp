package connectors_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
)

func TestWrapRequestVertexGoogleUnwrapsCountTokens(t *testing.T) {
	t.Parallel()

	wrapped := []byte(`{"generateContentRequest":{"model":"models/gemini-2.5-flash","contents":[{"role":"user","parts":[{"text":"hello"}]}],"systemInstruction":{"parts":[{"text":"be concise"}]},"tools":[{"functionDeclarations":[{"name":"lookup"}]}],"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}}}`)
	wrappedNoModel := []byte(`{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}}`)
	topLevel := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)

	vertexGemini := connectors.Config{
		Kind:            connectors.KindVertexAI,
		ProfileID:       "vertex-gemini",
		ProfileRevision: connectors.ProfileRevision,
	}
	vertexDefault := connectors.Config{
		Kind: connectors.KindVertexAI,
	}

	for _, tc := range []struct {
		name string
		cfg  connectors.Config
		body []byte
		want map[string]any
	}{
		{
			name: "vertex-gemini unwraps generateContentRequest and strips model",
			cfg:  vertexGemini,
			body: wrapped,
			want: map[string]any{
				"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
				"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be concise"}}},
				"tools":             []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup"}}}},
				"toolConfig":        map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}},
			},
		},
		{
			name: "default KindVertexAI resolves vertex-google and unwraps",
			cfg:  vertexDefault,
			body: wrapped,
			want: map[string]any{
				"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
				"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be concise"}}},
				"tools":             []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup"}}}},
				"toolConfig":        map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}},
			},
		},
		{
			name: "vertex-gemini unwraps generateContentRequest without model",
			cfg:  vertexGemini,
			body: wrappedNoModel,
			want: map[string]any{
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.cfg.WrapRequest(tc.body, "gemini-2.5-flash")
			var decoded map[string]any
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("unmarshal wrapped body: %v (%s)", err, got)
			}
			if _, hasWrapper := decoded["generateContentRequest"]; hasWrapper {
				t.Fatalf("expected generateContentRequest to be unwrapped, got %s", got)
			}
			if _, hasModel := decoded["model"]; hasModel {
				t.Fatalf("expected model to be stripped, got %s", got)
			}
			if !reflect.DeepEqual(decoded, tc.want) {
				t.Fatalf("WrapRequest() = %#v, want %#v", decoded, tc.want)
			}
		})
	}

	unchangedCases := []struct {
		name string
		cfg  connectors.Config
		body []byte
	}{
		{
			name: "vertex-gemini leaves top-level contents unchanged",
			cfg:  vertexGemini,
			body: topLevel,
		},
		{
			name: "vertex-gemini leaves non-object generateContentRequest null unchanged",
			cfg:  vertexGemini,
			body: []byte(`{"generateContentRequest":null}`),
		},
		{
			name: "vertex-gemini leaves non-object generateContentRequest string unchanged",
			cfg:  vertexGemini,
			body: []byte(`{"generateContentRequest":"not-an-object"}`),
		},
		{
			name: "vertex-gemini leaves non-object generateContentRequest array unchanged",
			cfg:  vertexGemini,
			body: []byte(`{"generateContentRequest":[]}`),
		},
		{
			name: "vertex-gemini leaves invalid JSON unchanged",
			cfg:  vertexGemini,
			body: []byte(`{invalid`),
		},
		{
			name: "vertex-anthropic leaves body untouched",
			cfg: connectors.Config{
				Kind:            connectors.KindVertexAI,
				ProfileID:       "vertex-anthropic",
				ProfileRevision: connectors.ProfileRevision,
			},
			body: wrapped,
		},
		{
			name: "vertex-openai leaves body untouched",
			cfg: connectors.Config{
				Kind:            connectors.KindVertexAI,
				ProfileID:       "vertex-openai",
				ProfileRevision: connectors.ProfileRevision,
			},
			body: wrapped,
		},
		{
			name: "direct KindGemini leaves generateContentRequest wrapped",
			cfg: connectors.Config{
				Kind:            connectors.KindGemini,
				ProfileID:       "gemini-generation",
				ProfileRevision: connectors.ProfileRevision,
			},
			body: wrapped,
		},
	}

	for _, tc := range unchangedCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.cfg.WrapRequest(tc.body, "gemini-2.5-flash")
			if !bytes.Equal(got, tc.body) {
				t.Fatalf("WrapRequest() = %s, want unchanged %s", got, tc.body)
			}
		})
	}
}
