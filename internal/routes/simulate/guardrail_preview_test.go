package simulate

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestPreviewExplainsStaticSurfaceLimits(t *testing.T) {
	d := guardrails.Revision{ID: "revision", GuardrailID: "check", ProjectID: "project", Type: "builtin.keywords",
		Configuration: json.RawMessage(`{"words":["private"]}`), TimeoutMS: 100, OnError: guardrail.FailClosed}
	engine, err := guardrails.Compile([]guardrails.Entry{
		{GuardrailID: d.GuardrailID, RevisionID: d.ID, Phase: guardrail.Input, Action: guardrail.Block},
		{GuardrailID: d.GuardrailID, RevisionID: d.ID, Phase: guardrail.OutputStream, Action: guardrail.Redact},
	}, map[string]guardrails.Revision{d.ID: d})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		operation, surface, mode string
		input, output            guardrails.CompatibilityNote
	}{
		{"generation", "openai-chat", "streaming", "", ""},
		{"generation", "cohere-chat-v2", "unary", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"generation", "mistral-fim", "unary", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"generation", "bedrock-converse", "streaming", "", guardrails.RewriteUnavailable},
		{"generation", "gemini-interactions", "unary", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"generation", "gemini-interactions", "streaming", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"image_generation", "openai", "streaming", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"image_edit", "openai", "streaming", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"speech", "openai", "streaming", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"transcription", "openai", "streaming", guardrails.SurfaceUninspected, guardrails.SurfaceUninspected},
		{"batch", "openai-batch", "unary", "", ""},
		{"batch", "anthropic-batch", "unary", "", ""},
		{"batch", "gemini-batch", "unary", "", ""},
		{"batch", "cloud-batch", "unary", "", ""},
	} {
		t.Run(tt.operation+"/"+tt.surface+"/"+tt.mode, func(t *testing.T) {
			route := routing.Route{
				Operations: []string{tt.operation}, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Behavior: routing.Behavior{Cache: &cache.Policy{}, ToolExecution: "gateway"},
			}
			profile, err := guardrailPreviewCompatibility(route, guardrailPreviewSelection{operation: tt.operation, surface: tt.surface, mode: tt.mode}, 1024)
			if err != nil {
				t.Fatal(err)
			}
			entries := engine.Preview(profile, func(guardrails.Placement) bool { return true })
			for i, want := range []guardrails.CompatibilityNote{tt.input, tt.output} {
				if want == "" && len(entries[i].Notes) == 0 {
					continue
				}
				if !slices.Equal(entries[i].Notes, []guardrails.CompatibilityNote{want}) {
					t.Errorf("%s notes = %v, want %v", entries[i].Phase, entries[i].Notes, want)
				}
			}
		})
	}
}
