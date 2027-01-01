package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/code/sessions"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	providerconfig "github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

type recordedCooldown struct {
	account        string
	model          string
	classification adapter.Classification
}

func TestCodeModelHintRefusalExplainsRetry(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	requestpolicy.WriteError(recorder, request, &code.Refusal{Status: http.StatusBadRequest, Code: "code_connection_model_required", RetryAt: &deadline})
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusBadRequest || recorder.Header().Get("Retry-After") == "" || body.Error.Code != "code_connection_model_required" || !strings.Contains(body.Error.Message, "X-OLP-Code-Model") || !strings.Contains(body.Error.Message, "Retry-After") {
		t.Fatalf("model hint refusal = %d, %v, %s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}

type codeKeyFixture struct{ authority authority.Authority }

func (k codeKeyFixture) Authenticate(string) (*authority.Authority, error) {
	return &k.authority, nil
}

type stalledRejectionBody struct {
	prefix  io.Reader
	waiting chan struct{}
	closed  chan struct{}
	started sync.Once
	stopped sync.Once
}

func (r *stalledRejectionBody) Read(body []byte) (int, error) {
	if n, _ := r.prefix.Read(body); n > 0 {
		return n, nil
	}
	r.started.Do(func() { close(r.waiting) })
	<-r.closed
	return 0, io.ErrClosedPipe
}

func (r *stalledRejectionBody) Close() error {
	r.stopped.Do(func() { close(r.closed) })
	return nil
}

type recordedDeactivation struct {
	account    string
	reason     string
	observedAt time.Time
}

type fakeCodeLedger struct {
	admitPermit      sessions.Permit
	connectionPermit sessions.Permit
	health           []code.HealthObservation
	deactivations    []recordedDeactivation
	cooldowns        []recordedCooldown
	outcomes         []code.Outcome
	settlements      []code.Usage
	confirmations    int
	cooldownErr      error
	threadStatus     code.ThreadStatus
	threadErr        error
	threadIdentity   code.Identity
	threadKey        string
	threadCalls      int
}

func TestCodeAttemptChatTracksEveryChoice(t *testing.T) {
	for _, tc := range []struct {
		name       string
		count      int64
		choices    []string
		stream     bool
		done       bool
		incomplete bool
		unknown    bool
	}{
		{name: "single choice at EOF", count: 1, choices: []string{`{"index":0,"finish_reason":"stop"}`}, stream: true},
		{name: "single choice without index", count: 1, choices: []string{`{"finish_reason":"stop"}`}, stream: true},
		{name: "interleaved completion at EOF", choices: []string{`{"index":0,"finish_reason":null},{"index":1,"finish_reason":null}`, `{"index":1,"finish_reason":"stop"}`, `{"index":0,"finish_reason":"tool_calls"}`}, stream: true},
		{name: "unfinished second choice at EOF", choices: []string{`{"index":1,"finish_reason":null}`, `{"index":0,"finish_reason":"stop"}`}, stream: true, incomplete: true},
		{name: "unfinished choice with DONE", choices: []string{`{"index":0,"finish_reason":"stop"},{"index":1,"finish_reason":null}`}, stream: true, done: true, incomplete: true},
		{name: "stream length before stop", choices: []string{`{"index":0,"finish_reason":"length"}`, `{"index":1,"finish_reason":"stop"}`}, stream: true, done: true, incomplete: true},
		{name: "stream length after stop", choices: []string{`{"index":1,"finish_reason":"stop"}`, `{"index":0,"finish_reason":"length"}`}, stream: true, incomplete: true},
		{name: "unary length before stop", choices: []string{`{"index":0,"finish_reason":"length"},{"index":1,"finish_reason":"stop"}`}, incomplete: true},
		{name: "unary length after stop", choices: []string{`{"index":1,"finish_reason":"stop"},{"index":0,"finish_reason":"length"}`}, incomplete: true},
		{name: "unseen second choice at EOF", choices: []string{`{"index":0,"finish_reason":"stop"}`}, stream: true, incomplete: true},
		{name: "unseen second choice with DONE", choices: []string{`{"index":0,"finish_reason":"stop"}`}, stream: true, done: true, incomplete: true},
		{name: "unseen second choice in unary", choices: []string{`{"index":0,"finish_reason":"stop"}`}, incomplete: true},
		{name: "conflicting length then stop", count: 1, choices: []string{`{"index":0,"finish_reason":"length"}`, `{"index":0,"finish_reason":"stop"}`}, stream: true, incomplete: true},
		{name: "conflicting stop then length", count: 1, choices: []string{`{"index":0,"finish_reason":"stop"}`, `{"index":0,"finish_reason":"length"}`}, stream: true, incomplete: true},
		{name: "wrong second index", choices: []string{`{"index":1,"finish_reason":"stop"},{"index":2,"finish_reason":"stop"}`}, incomplete: true},
		{name: "negative index", count: 1, choices: []string{`{"index":-1,"finish_reason":"stop"}`}, incomplete: true},
		{name: "fractional index", count: 1, choices: []string{`{"index":0.5,"finish_reason":"stop"}`}, incomplete: true},
		{name: "missing multi-choice indices", choices: []string{`{"finish_reason":"stop"},{"finish_reason":"stop"}`}, incomplete: true},
		{name: "missing multi-choice stream indices", choices: []string{`{"finish_reason":"stop"}`, `{"finish_reason":"stop"}`}, stream: true, done: true, incomplete: true},
		{name: "usage only at EOF", count: 1, stream: true, incomplete: true},
		{name: "empty stream at EOF", count: 1, stream: true, incomplete: true, unknown: true},
		{name: "no choices with DONE", count: 1, stream: true, done: true, incomplete: true},
		{name: "unary complete", choices: []string{`{"index":1,"finish_reason":"stop"},{"index":0,"finish_reason":"stop"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger := &fakeCodeLedger{}
			attempt := glmAttempt(t, ledger, time.Now(), "v1/chat/completions")
			choices := int64(2)
			if tc.count != 0 {
				choices = tc.count
			}
			request, err := codewire.ClassifyChat(fmt.Appendf(nil, `{"model":"glm-model","n":%d,"messages":[{"role":"user","content":"fixture"}]}`, choices), http.Header{})
			if err != nil {
				t.Fatal(err)
			}
			attempt.observer = codeObserver(attempt.endpoint, request.ChatChoices)
			attempt.end.dispatched = true
			body := func() string {
				if !tc.stream {
					return `{"choices":[` + tc.choices[0] + `],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`
				}
				var stream strings.Builder
				for _, choices := range tc.choices {
					fmt.Fprintf(&stream, "data: {\"choices\":[%s]}\n\n", choices)
				}
				if !tc.unknown {
					stream.WriteString("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":3,\"total_tokens\":5}}\n\n")
				}
				if tc.done {
					stream.WriteString("data: [DONE]\n\n")
				}
				return stream.String()
			}()
			header := http.Header{}
			if tc.stream {
				header.Set("Content-Type", "text/event-stream")
			}
			attempt.response(t.Context(), http.StatusOK, header)
			writer := httptest.NewRecorder()
			attempt.deliverNativeResponse(t.Context(), writer, &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body))}, "", nil)
			attempt.finish(t.Context())
			if writer.Body.String() != body {
				t.Fatalf("forwarded response = %q, want %q", writer.Body.String(), body)
			}
			want := "completed"
			if tc.incomplete {
				want = "incomplete"
			}
			if len(ledger.outcomes) != 2 || ledger.outcomes[1].Origin != "upstream" || ledger.outcomes[1].Kind != want {
				t.Fatalf("outcomes = %+v, want upstream %s", ledger.outcomes, want)
			}
			if tc.incomplete && len(ledger.health) != 0 || !tc.incomplete && (len(ledger.health) != 1 || ledger.health[0].Status != "healthy") {
				t.Fatalf("health = %+v, incomplete = %t", ledger.health, tc.incomplete)
			}
			if len(ledger.settlements) != 1 {
				t.Fatalf("settlements = %+v", ledger.settlements)
			}
			if total := ledger.settlements[0].Total; tc.unknown && total != nil || !tc.unknown && (total == nil || *total != 5) {
				t.Fatalf("reported usage lost, settlements = %+v", ledger.settlements)
			}
		})
	}
}

func (f *fakeCodeLedger) Models(context.Context, code.Route, string) (client.Offers, error) {
	return client.Offers{}, nil
}
func (f *fakeCodeLedger) ThreadStatus(_ context.Context, _ code.Route, key string, identity code.Identity, _ time.Time) (code.ThreadStatus, error) {
	f.threadCalls++
	f.threadKey = key
	f.threadIdentity = identity
	return f.threadStatus, f.threadErr
}
func (f *fakeCodeLedger) Admit(context.Context, sessions.Admission) (sessions.Permit, error) {
	return f.admitPermit, nil
}
func (f *fakeCodeLedger) BindConnection(context.Context, code.Route, string, code.Identity, string, []string) (sessions.Permit, error) {
	return f.connectionPermit, nil
}
func (f *fakeCodeLedger) MarkDispatched(context.Context, string) error { return nil }
func (f *fakeCodeLedger) ConfirmNonexecution(context.Context, string, int) error {
	f.confirmations++
	return nil
}
func (f *fakeCodeLedger) ObserveCooldown(context.Context, string, time.Time) error { return nil }
func (f *fakeCodeLedger) ObserveCooldownClass(_ context.Context, account, model string, classification adapter.Classification, _ time.Time) error {
	if classification.Scope == adapter.ScopeModel && model == "" {
		return code.Refuse(400, "code_cooldown_invalid")
	}
	if f.cooldownErr != nil {
		return f.cooldownErr
	}
	f.cooldowns = append(f.cooldowns, recordedCooldown{account: account, model: model, classification: classification})
	return nil
}
func (f *fakeCodeLedger) Settle(_ context.Context, _ string, usage code.Usage) error {
	f.settlements = append(f.settlements, usage)
	return nil
}
func (f *fakeCodeLedger) Abort(context.Context, string) error { return nil }
func (f *fakeCodeLedger) ObserveHealth(_ context.Context, _ string, observation code.HealthObservation) error {
	f.health = append(f.health, observation)
	return nil
}
func (f *fakeCodeLedger) DeactivateAccount(_ context.Context, account, reason string, observedAt time.Time) error {
	f.deactivations = append(f.deactivations, recordedDeactivation{account: account, reason: reason, observedAt: observedAt})
	return nil
}
func (f *fakeCodeLedger) ObserveAllowance(context.Context, string, code.Allowance) error {
	return nil
}
func (f *fakeCodeLedger) ObserveAllowanceCharge(context.Context, string, json.RawMessage) error {
	return nil
}
func (f *fakeCodeLedger) ObserveReference(context.Context, string, string) error { return nil }
func (f *fakeCodeLedger) ObserveOutcome(_ context.Context, _ string, outcome code.Outcome) error {
	f.outcomes = append(f.outcomes, outcome)
	return nil
}
func (f *fakeCodeLedger) RecordRefusal(context.Context, code.Route, string, string, string) error {
	return nil
}
func (f *fakeCodeLedger) ResolvePaidFallback(context.Context, sessions.Admission, authority.Authority) (*code.Operation, error) {
	return nil, nil
}
func (f *fakeCodeLedger) ResolvePaidModel(context.Context, sessions.Admission, authority.Authority) (code.Operation, error) {
	return code.Operation{}, errors.New("unexpected paid model resolution")
}
func (f *fakeCodeLedger) AdmitPaid(context.Context, sessions.PaidAdmission) (sessions.PaidPermit, error) {
	return sessions.PaidPermit{}, errors.New("unexpected paid admission")
}

func codexAttempt(t *testing.T, ledger *fakeCodeLedger, now time.Time) *codeAttempt {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterCodex)
	if !ok {
		t.Fatal("codex vendor missing")
	}
	endpoint, ok := vendor.Endpoint("responses")
	if !ok {
		t.Fatal("codex responses endpoint missing")
	}
	server := &Forwarder{now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)), ledger: ledger}
	return &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder:   server,
			permit:      sessions.Permit{Account: code.Account{ID: "account"}, Attempt: code.Attempt{ID: "attempt"}},
			config:      routing.Configuration{Identity: providerconfig.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
			endpoint:    endpoint,
			model:       "gpt-model",
			publicModel: "public-model",
		},
		observer: codeObserver(endpoint, 1),
	}
}

func TestTranslatedRecoveryKeepsProvenReplay(t *testing.T) {
	ledger := &fakeCodeLedger{}
	attempt := codexAttempt(t, ledger, time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC))
	attempt.permit.InitialRecovery = true
	attempt.end.dispatched = true
	response := &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`))}
	attempt.response(t.Context(), response.StatusCode, response.Header)
	recovery, err := attempt.recover(t.Context(), response, code.Route{InitialRecoveryAttempts: 1}, nil, true)
	if err != nil || recovery == nil || ledger.confirmations != 1 || len(ledger.cooldowns) != 1 || ledger.cooldowns[0].classification.Class != code.CooldownQuota {
		t.Fatalf("recovery = %+v, error = %v, confirmations = %d, cooldowns = %+v", recovery, err, ledger.confirmations, ledger.cooldowns)
	}
}

func TestObserveCooldownClassDeactivatesAccountWithoutTemporaryHealth(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := codexAttempt(t, ledger, now)
	attempt.end.dispatched = true
	attempt.response(t.Context(), http.StatusForbidden, http.Header{})
	classification, ok := attempt.observeCooldownClass(t.Context(), code.Observation{
		Status:        http.StatusForbidden,
		RejectionBody: []byte(`{"error":{"type":"account_suspended","message":"Your account has been suspended"}}`),
	})
	if !ok || !classification.DeactivateCredential || !classification.SuppressFallback {
		t.Fatalf("observeCooldownClass = %+v, %v, want DeactivateCredential & SuppressFallback", classification, ok)
	}
	attempt.finish(t.Context())
	if len(ledger.deactivations) != 1 || ledger.deactivations[0].account != "account" || ledger.deactivations[0].reason != "codex_account_deactivated" || !ledger.deactivations[0].observedAt.Equal(now) {
		t.Fatalf("deactivations = %+v, want 1 deactivation for account at %s", ledger.deactivations, now)
	}
	if len(ledger.health) != 0 {
		t.Fatalf("health = %+v, want no temporary unavailable observation after deactivation", ledger.health)
	}
	if len(ledger.cooldowns) != 0 {
		t.Fatalf("cooldowns = %+v, want no cooldown after deactivation", ledger.cooldowns)
	}
}

func TestTransientUnauthorizedDoesNotDeactivateAccount(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := codexAttempt(t, ledger, now)
	attempt.end.dispatched = true
	attempt.response(t.Context(), http.StatusUnauthorized, http.Header{})
	classification, ok := attempt.observeCooldownClass(t.Context(), code.Observation{
		Status:        http.StatusUnauthorized,
		RejectionBody: []byte(`{"error":{"type":"authentication_error","code":"token_expired","message":"Access token expired"}}`),
	})
	if ok || classification.DeactivateCredential {
		t.Fatalf("observeCooldownClass(transient 401) = %+v, %v, want unclassified", classification, ok)
	}
	attempt.finish(t.Context())
	if len(ledger.deactivations) != 0 {
		t.Fatalf("deactivations = %+v, want none for transient 401", ledger.deactivations)
	}
	if len(ledger.health) != 1 || ledger.health[0].Status != "unavailable" {
		t.Fatalf("health = %+v, want temporary unavailable observation for transient 401", ledger.health)
	}
}

func TestExhaustedRecoveryAndRepeatObserveDeduplicateCooldownEscalation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)

	t.Run("exhausted recovery followed by deliverNativeResponse observes cooldown once", func(t *testing.T) {
		t.Parallel()
		ledger := &fakeCodeLedger{}
		attempt := codexAttempt(t, ledger, now)
		attempt.adapter = code.AdapterCodex
		attempt.forwarder.pacer = newCodexPacer()
		attempt.permit.InitialRecovery = true
		attempt.end.dispatched = true

		body := `{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`
		response := &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		attempt.response(t.Context(), response.StatusCode, response.Header)

		// Exhausted ordinal (2 > InitialRecoveryAttempts=1) returns nil, nil and falls through to delivery.
		recovery, err := attempt.recover(t.Context(), response, code.Route{InitialRecoveryAttempts: 1}, &sessions.Recovery{Number: 1}, false)
		if err != nil || recovery != nil {
			t.Fatalf("exhausted recover = (%+v, %v), want (nil, nil)", recovery, err)
		}
		writer := httptest.NewRecorder()
		attempt.deliverNativeResponse(t.Context(), writer, response, "", nil)
		if writer.Code != http.StatusTooManyRequests {
			t.Fatalf("delivered status = %d, want 429", writer.Code)
		}
		if len(ledger.cooldowns) != 1 {
			t.Fatalf("cooldown observations = %d, want 1", len(ledger.cooldowns))
		}
	})

	t.Run("repeated observeCooldownClass on same Codex rate-limit attempt escalates once", func(t *testing.T) {
		t.Parallel()
		ledger := &fakeCodeLedger{}
		attempt := codexAttempt(t, ledger, now)
		attempt.adapter = code.AdapterCodex
		attempt.forwarder.pacer = newCodexPacer()
		attempt.end.dispatched = true

		headers := http.Header{"Retry-After": []string{"10"}}
		attempt.response(t.Context(), http.StatusTooManyRequests, headers)
		obs := code.Observation{
			Status:        http.StatusTooManyRequests,
			RejectionBody: []byte(`{"error":{"type":"rate_limit_exceeded","code":"rate_limit_exceeded"}}`),
			RetryAfter:    []string{"10"},
		}
		first, ok1 := attempt.observeCooldownClass(t.Context(), obs)
		second, ok2 := attempt.observeCooldownClass(t.Context(), obs)
		if !ok1 || !ok2 {
			t.Fatalf("observeCooldownClass ok = (%v, %v), want (true, true)", ok1, ok2)
		}
		if !first.RetryAt.Equal(now.Add(10 * time.Second)) {
			t.Fatalf("first RetryAt = %v, want unescalated %v", first.RetryAt, now.Add(10*time.Second))
		}
		if !second.RetryAt.Equal(first.RetryAt) {
			t.Fatalf("cached second RetryAt = %v, want %v", second.RetryAt, first.RetryAt)
		}
		if len(ledger.cooldowns) != 1 {
			t.Fatalf("ledger cooldown count = %d, want 1", len(ledger.cooldowns))
		}
		// Next independent failure on the same account should see streak=2 (20s), not streak=3 (40s).
		next := attempt.forwarder.pacer.EscalateCooldown(attempt.permit.Account.ID, adapter.Classification{
			Class:   code.CooldownRate,
			Scope:   adapter.ScopeCredential,
			RetryAt: now.Add(10 * time.Second),
		}, now.Add(time.Second))
		if got := next.RetryAt.Sub(now.Add(time.Second)); got != 20*time.Second {
			t.Fatalf("subsequent escalation delta = %v, want 20s (proving prior attempt incremented streak once)", got)
		}
	})
}
