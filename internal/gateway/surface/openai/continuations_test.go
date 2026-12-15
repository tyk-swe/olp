package openai

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type continuationRuntime struct{ publishedRuntime }

func (continuationRuntime) Authenticate(string) (*authority.Authority, error) {
	return &authority.Authority{ID: "caller", Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}, nil
}

func TestContinuationRefusesBeforeResourceLookup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		headers []string
		code    string
	}{
		{"missing", nil, "state_carrier"},
		{"unsupported", []string{"unknown"}, "state_carrier"},
		{"ambiguous", []string{interaction.ContinuationV1, interaction.ContinuationV1}, "state_carrier"},
		{"forbidden", []string{interaction.ContinuationV1}, "policy_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gw := kernel.New(kernel.Options{Runtime: continuationRuntime{}, Egress: &egress.Policy{}, Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" }}, kernel.Config{})
			r := httptest.NewRequest("GET", "/v1/continuations/attempt", nil)
			r.Header.Set("Authorization", "Bearer test-key")
			for _, value := range tc.headers {
				r.Header.Add(refs.ContinuationHeader, value)
			}
			w := httptest.NewRecorder()
			s := surface{kernel: Dependencies{Entry: gw.Entry}}
			s.recoverContinuation(w, r)
			var got struct{ Error struct{ Code string } }
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Error.Code != tc.code {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}
