package guardrails

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	policy "github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type policyRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (p policyRuntime) Release() *release.Release { return p.installed }
func (policyRuntime) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ID: "key", ProjectID: &token, Policy: authority.KeyPolicy{Scopes: []string{"guardrails"}}}, nil
}

func TestApplyPolicy(t *testing.T) {
	t.Parallel()
	rule := policy.Revision{
		ID: "rule", GuardrailID: "guard", ProjectID: "team", Type: "builtin.keywords",
		Configuration: json.RawMessage(`{"words":["private"]}`), TimeoutMS: 1000, OnError: guardrail.FailClosed,
	}
	revision := policy.PolicyRevision{
		ID: "revision", ProjectID: rule.ProjectID,
		Entries: []policy.Entry{{RevisionID: rule.ID, GuardrailID: rule.GuardrailID, Phase: guardrail.Input, Action: guardrail.Block}},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Guardrails: &policy.Registry{
			Definitions: map[string]policy.Revision{rule.ID: rule},
			Policies:    map[string]policy.PolicyRevision{revision.ID: revision},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	k := kernel.New(kernel.Options{Getenv: func(string) string { return "" }, Runtime: policyRuntime{installed: installed}, Log: slog.New(slog.DiscardHandler), Egress: &egress.Policy{}}, kernel.Config{MaxInFlight: 1})
	mux := http.NewServeMux()
	Register(Dependencies{Settle: k.Settle, Gate: k.Entry.Gate, NewRequest: k.Inference.NewGuardrailCall, StartSession: k.Inference.StartGuardrailSession}, mux)
	const valid = `{"policy_revision_id":"revision","phase":"input","segments":[{"id":"s","text":"hello"}]}`
	if !k.Entry.Gate.Admit(t.Context()) {
		t.Fatal("no capacity")
	}
	busy := httptest.NewRecorder()
	mux.ServeHTTP(busy, httptest.NewRequest("POST", "/v1/guardrails/apply", nil))
	k.Entry.Gate.Release(t.Context())
	if busy.Code != 503 || !strings.Contains(busy.Body.String(), "request_admission_overloaded") {
		t.Fatalf("overload %d %s", busy.Code, busy.Body)
	}
	invalid := httptest.NewRequest("POST", "/v1/guardrails/apply", strings.NewReader(valid))
	invalid.Header.Set("Authorization", "Bearer team")
	invalid.Header.Set("X-OLP-Attribution", "[]")
	refused := httptest.NewRecorder()
	mux.ServeHTTP(refused, invalid)
	if refused.Code != 400 || !strings.Contains(refused.Body.String(), "invalid_attribution") {
		t.Fatalf("attribution %d %s", refused.Code, refused.Body)
	}
	for _, tc := range []struct {
		token, body string
		status      int
		blocked     bool
	}{
		{"", "{", 401, false},
		{"team", valid + "{}", 400, false},
		{"other", valid, 422, false},
		{"team", strings.Replace(valid, `"revision"`, `"unknown"`, 1), 422, false},
		{"team", valid, 200, false}, {"team", strings.Replace(valid, "hello", "private", 1), 200, true},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/guardrails/apply", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-OLP-Guardrails", "true")
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("key %q body %s got %d %s", tc.token, tc.body, w.Code, w.Body)
		}
		if tc.status != 200 {
			if strings.Contains(w.Body.String(), "hello") {
				t.Fatalf("refusal leaked segment %s", w.Body)
			}
			continue
		}
		var result policy.AppliedResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Blocked != tc.blocked || len(result.Decisions) != 1 {
			t.Fatalf("policy result %s (%v)", w.Body, err)
		}
		decision := result.Decisions[0]
		if decision.GuardrailID != rule.GuardrailID || decision.Action != guardrail.Block || decision.Phase != guardrail.Input {
			t.Fatalf("unexpected decision %+v", decision)
		}
		wantHeader := ""
		if tc.blocked {
			wantHeader = decision.GuardrailID + "@" + decision.Revision + ":" + string(decision.Outcome)
		}
		if got := w.Header().Get("X-OLP-Guardrails"); got != wantHeader {
			t.Fatalf("decision %+v header %q", decision, got)
		}
		if !tc.blocked && (len(result.Segments) != 1 || result.Segments[0].Text != "hello" || result.Segments[0].ID != "s") {
			t.Fatalf("allowed segments %s", w.Body)
		}
	}
}
