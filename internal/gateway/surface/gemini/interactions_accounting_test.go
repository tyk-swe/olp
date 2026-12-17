package gemini

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/usage"
)

func TestInteractionStorageDefaultReachesProvider(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		options     string
		allow, want bool
	}{
		{"", false, false},
		{`,"store":null`, false, false},
		{`,"store":null`, true, true},
		{`,"store":true`, false, true},
		{`,"store":false`, true, false},
	} {
		body := []byte(`{"model":"route","input":"hi","stream":null,"background":null,"previous_interaction_id":null` + tc.options + `}`)
		input, err := parseInteraction(body, len(body), tc.allow)
		if err != nil {
			t.Fatal(err)
		}
		sent, err := input.Bind("upstream", "")
		var request struct{ Store *bool }
		if err != nil || input.Store != tc.want || json.Unmarshal(sent, &request) != nil || request.Store == nil || *request.Store != tc.want {
			t.Fatalf("bound request = %s, %v, want store=%t", sent, err, tc.want)
		}
	}
}

func TestInteractionUsageSettlesWhenTheTurnFinishes(t *testing.T) {
	t.Parallel()
	const reported = `{"usage":{"total_input_tokens":10,"total_output_tokens":5}}`
	const invalid = `{"usage":{"total_input_tokens":10,"total_output_tokens":-1}}`
	for _, tc := range []struct {
		name, status, object string
		want                 usage.UsageEvidence
	}{
		{"in progress", "in_progress", reported, usage.EvidenceObservedIncompleteUncertain},
		{"completed", "completed", reported, usage.EvidenceObservedComplete},
		{"handed back to the caller", "requires_action", reported, usage.EvidenceObservedComplete},
		{"missing usage", "completed", `{}`, usage.EvidenceUnobservedUncertain},
		{"invalid usage", "completed", invalid, usage.EvidenceUnobservedUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSON([]byte(tc.object), oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			got := terminalEvidence(tc.status, doc.Root())
			if got.Evidence != tc.want {
				t.Fatalf("usage evidence = %v, want %v", got.Evidence, tc.want)
			}
			if !tc.want.Observed() {
				if got.InputTokens != nil || got.OutputTokens != nil {
					t.Fatal("missing or invalid evidence provided billable token counts")
				}
				return
			}
			if got.InputTokens == nil || *got.InputTokens != 10 || got.OutputTokens == nil || *got.OutputTokens != 5 {
				t.Fatal("billing evidence lost the reported token counts")
			}
		})
	}
}

func TestInteractionUsageAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, object, want string }{
		{"totals", `{"usage":{"total_input_tokens":10,"total_output_tokens":5,"total_cached_tokens":4,"total_tokens":15}}`,
			`{"input_tokens":10,"output_tokens":5,"total_tokens":15,"cached_input_tokens":4}`},
		{"tool use and thoughts are billed", `{"usage":{"total_input_tokens":10,"total_output_tokens":5,"total_tool_use_tokens":3,"total_thought_tokens":2,"total_tokens":15}}`,
			`{"input_tokens":13,"output_tokens":7,"total_tokens":20,"reasoning_tokens":2}`},
		{"larger reported total", `{"usage":{"total_input_tokens":10,"total_output_tokens":5,"total_tokens":18}}`,
			`{"input_tokens":10,"output_tokens":5,"total_tokens":18}`},
		{"no usage", `{"status":"completed"}`, `null`},
		{"output missing", `{"usage":{"total_input_tokens":10}}`, `null`},
		{"negative output", `{"usage":{"total_input_tokens":10,"total_output_tokens":-1}}`, `null`},
		{"negative thoughts", `{"usage":{"total_input_tokens":10,"total_output_tokens":5,"total_thought_tokens":-1}}`, `null`},
		{"cached above input", `{"usage":{"total_input_tokens":10,"total_output_tokens":5,"total_cached_tokens":11}}`, `null`},
		{"fractional count", `{"usage":{"total_input_tokens":10.5,"total_output_tokens":5}}`, `null`},
		// Usage and ModalityTokens in https://ai.google.dev/static/api/interactions.openapi.json, accessed 2026-11-28.
		{"modality shares", `{"usage":{"total_input_tokens":20,"total_output_tokens":9,"total_cached_tokens":8,"input_tokens_by_modality":[{"modality":"text","tokens":5},{"modality":"audio","tokens":7},{"modality":"image","tokens":3},{"modality":"video","tokens":5}],"cached_tokens_by_modality":[{"modality":"audio","tokens":2},{"modality":"image","tokens":4}],"output_tokens_by_modality":[{"modality":"text","tokens":2},{"modality":"audio","tokens":6},{"modality":"image","tokens":1}]}}`,
			`{"input_tokens":20,"output_tokens":9,"total_tokens":29,"cached_input_tokens":8,"audio_input_tokens":7,"cached_audio_input_tokens":2,"audio_output_tokens":6,"image_input_tokens":8,"cached_image_input_tokens":4,"image_output_tokens":1}`},
		{"negative modality tokens", `{"usage":{"total_input_tokens":10,"total_output_tokens":5,"output_tokens_by_modality":[{"modality":"audio","tokens":-1}]}}`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSON([]byte(tc.object), oif.Limits{MaxBytes: 1 << 12, MaxDepth: 8, MaxNodes: 64})
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(interactionUsage(doc.Root()))
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != tc.want {
				t.Fatalf("usage = %s, want %s", encoded, tc.want)
			}
		})
	}
}
