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
}
