package connectors

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestWrapDocument(t *testing.T) {
	vertexCfg := Config{
		Kind:            KindVertexAI,
		VendorID:        "anthropic",
		AuthMode:        AuthServiceAccount,
		ProfileID:       "vertex-anthropic",
		ProfileRevision: ProfileRevision,
	}
	bedrockCfg := Config{
		Kind:            KindBedrock,
		VendorID:        "anthropic",
		AuthMode:        AuthStatic,
		ProfileID:       "bedrock-anthropic-invoke",
		ProfileRevision: ProfileRevision,
	}

	doc, err := oif.ParseJSON([]byte(`{"model":"claude-3-7-sonnet","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("vertex-anthropic sets anthropic_version and removes model while keeping stream", func(t *testing.T) {
		wrapped, changed, err := vertexCfg.WrapDocument(doc, wire.Anthropic)
		if err != nil || !changed {
			t.Fatalf("WrapDocument() = changed:%v err:%v", changed, err)
		}
		var out map[string]any
		if err := json.Unmarshal(wrapped.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["anthropic_version"] != "vertex-2023-10-16" {
			t.Fatalf("anthropic_version = %#v", out["anthropic_version"])
		}
		if _, exists := out["model"]; exists {
			t.Fatal("model should be removed")
		}
		if out["stream"] != true {
			t.Fatalf("stream = %#v, want true", out["stream"])
		}
	})

	t.Run("bedrock-anthropic-invoke sets anthropic_version and removes model and stream", func(t *testing.T) {
		wrapped, changed, err := bedrockCfg.WrapDocument(doc, wire.Anthropic)
		if err != nil || !changed {
			t.Fatalf("WrapDocument() = changed:%v err:%v", changed, err)
		}
		var out map[string]any
		if err := json.Unmarshal(wrapped.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["anthropic_version"] != "bedrock-2023-05-31" {
			t.Fatalf("anthropic_version = %#v", out["anthropic_version"])
		}
		if _, exists := out["model"]; exists {
			t.Fatal("model should be removed")
		}
		if _, exists := out["stream"]; exists {
			t.Fatal("stream should be removed for bedrock-anthropic-invoke")
		}
	})

	t.Run("colliding anthropic_version fails", func(t *testing.T) {
		bad, _ := oif.ParseJSON([]byte(`{"anthropic_version":"wrong","max_tokens":16}`), oif.Limits{})
		if _, _, err := vertexCfg.WrapDocument(bad, wire.Anthropic); err == nil {
			t.Fatal("expected collision error")
		}
	})

	t.Run("already wrapped document is a no-op", func(t *testing.T) {
		already, _ := oif.ParseJSON([]byte(`{"anthropic_version":"vertex-2023-10-16","max_tokens":16}`), oif.Limits{})
		got, changed, err := vertexCfg.WrapDocument(already, wire.Anthropic)
		if err != nil || changed || got != already {
			t.Fatalf("expected no-op, got changed=%v err=%v", changed, err)
		}
	})

	t.Run("non-anthropic wire fails", func(t *testing.T) {
		if _, _, err := vertexCfg.WrapDocument(doc, wire.Chat); err == nil {
			t.Fatal("expected dialect error")
		}
	})

	t.Run("bedrock-anthropic-invoke maps Anthropic-Beta header into deduplicated anthropic_beta array", func(t *testing.T) {
		cfg := bedrockCfg.WithSemanticHeader("Anthropic-Beta", " prompt-caching-2024-07-31 , computer-use-2025-01-24 , prompt-caching-2024-07-31 , ")
		wrapped, changed, err := cfg.WrapDocument(doc, wire.Anthropic)
		if err != nil || !changed {
			t.Fatalf("WrapDocument() = changed:%v err:%v", changed, err)
		}
		var out map[string]any
		if err := json.Unmarshal(wrapped.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		want := []any{"prompt-caching-2024-07-31", "computer-use-2025-01-24"}
		got, ok := out["anthropic_beta"].([]any)
		if !ok || len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("anthropic_beta = %#v, want %#v", out["anthropic_beta"], want)
		}
	})

	t.Run("bedrock-anthropic-invoke merges existing anthropic_beta body array with header in deterministic order", func(t *testing.T) {
		withBodyBeta, err := oif.ParseJSON([]byte(`{"model":"claude-3-7-sonnet","max_tokens":16,"anthropic_beta":["body-flag","shared-flag"],"messages":[{"role":"user","content":"hi"}]}`), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		cfg := bedrockCfg.WithSemanticHeader("Anthropic-Beta", "profile-flag,shared-flag,caller-flag")
		wrapped, changed, err := cfg.WrapDocument(withBodyBeta, wire.Anthropic)
		if err != nil || !changed {
			t.Fatalf("WrapDocument() = changed:%v err:%v", changed, err)
		}
		var out map[string]any
		if err := json.Unmarshal(wrapped.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		want := []any{"body-flag", "shared-flag", "profile-flag", "caller-flag"}
		got, ok := out["anthropic_beta"].([]any)
		if !ok || len(got) != len(want) {
			t.Fatalf("anthropic_beta = %#v, want %#v", out["anthropic_beta"], want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("anthropic_beta[%d] = %#v, want %#v (full: %#v)", i, got[i], want[i], got)
			}
		}
	})

	t.Run("bedrock-anthropic-invoke already wrapped with matching anthropic_beta is a no-op", func(t *testing.T) {
		already, err := oif.ParseJSON([]byte(`{"anthropic_version":"bedrock-2023-05-31","anthropic_beta":["flag-a"],"max_tokens":16}`), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		cfg := bedrockCfg.WithSemanticHeader("Anthropic-Beta", "flag-a")
		got, changed, err := cfg.WrapDocument(already, wire.Anthropic)
		if err != nil || changed || got != already {
			t.Fatalf("expected no-op, got changed=%v err=%v", changed, err)
		}
	})

	t.Run("bedrock-anthropic-invoke rejects invalid existing anthropic_beta field", func(t *testing.T) {
		invalidBodies := []string{
			`{"max_tokens":16,"anthropic_beta":"prompt-caching-2024-07-31"}`,
			`{"max_tokens":16,"anthropic_beta":123}`,
			`{"max_tokens":16,"anthropic_beta":null}`,
			`{"max_tokens":16,"anthropic_beta":{"flag":true}}`,
			`{"max_tokens":16,"anthropic_beta":["valid",123]}`,
			`{"max_tokens":16,"anthropic_beta":[""]}`,
			`{"max_tokens":16,"anthropic_beta":["   "]}`,
		}
		for _, raw := range invalidBodies {
			bad, err := oif.ParseJSON([]byte(raw), oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := bedrockCfg.WrapDocument(bad, wire.Anthropic); err == nil {
				t.Errorf("WrapDocument(%s) without header: expected error, got nil", raw)
			}
			withHeader := bedrockCfg.WithSemanticHeader("Anthropic-Beta", "extra-flag")
			if _, _, err := withHeader.WrapDocument(bad, wire.Anthropic); err == nil {
				t.Errorf("WrapDocument(%s) with header: expected error, got nil", raw)
			}
		}
	})

	t.Run("vertex-anthropic does not write anthropic_beta into body", func(t *testing.T) {
		cfg := vertexCfg.WithSemanticHeader("Anthropic-Beta", "prompt-caching-2024-07-31")
		wrapped, changed, err := cfg.WrapDocument(doc, wire.Anthropic)
		if err != nil || !changed {
			t.Fatalf("WrapDocument() = changed:%v err:%v", changed, err)
		}
		var out map[string]any
		if err := json.Unmarshal(wrapped.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if _, exists := out["anthropic_beta"]; exists {
			t.Fatalf("vertex-anthropic should not write anthropic_beta to body: %#v", out["anthropic_beta"])
		}
	})
}
