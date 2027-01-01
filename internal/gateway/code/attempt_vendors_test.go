package code

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func glmAttempt(t *testing.T, ledger *fakeCodeLedger, now time.Time, path string) *codeAttempt {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterZAICoding)
	if !ok {
		t.Fatal("glm vendor missing")
	}
	endpoint, ok := vendor.Endpoint(path)
	if !ok {
		t.Fatal("glm endpoint missing")
	}
	server := &Forwarder{now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)), ledger: ledger}
	return &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder:   server,
			permit:      sessions.Permit{InitialRecovery: true, Account: code.Account{ID: "account"}, Attempt: code.Attempt{ID: "attempt"}},
			config:      routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.ZAIProfile}},
			endpoint:    endpoint,
			model:       "glm-model",
			publicModel: "glm-model",
		},
		observer: codeObserver(endpoint, 1),
	}
}

type chargeLedger struct {
	charge  json.RawMessage
	attempt string
}

func (l *chargeLedger) ResolvePaidFallback(context.Context, sessions.Admission, authority.Authority) (*code.Operation, error) {
	return nil, nil
}
func (l *chargeLedger) ResolvePaidModel(context.Context, sessions.Admission, authority.Authority) (code.Operation, error) {
	return code.Operation{}, errors.New("unexpected paid model resolution")
}
func (l *chargeLedger) AdmitPaid(context.Context, sessions.PaidAdmission) (sessions.PaidPermit, error) {
	return sessions.PaidPermit{}, errors.New("unexpected paid admission")
}

func (l *chargeLedger) Models(context.Context, code.Route, string) (client.Offers, error) {
	return nil, nil
}
func (l *chargeLedger) ThreadStatus(context.Context, code.Route, string, code.Identity, time.Time) (code.ThreadStatus, error) {
	return code.ThreadStatus{}, nil
}
func (l *chargeLedger) Admit(context.Context, sessions.Admission) (sessions.Permit, error) {
	return sessions.Permit{}, nil
}
func (l *chargeLedger) BindConnection(context.Context, code.Route, string, code.Identity, string, []string) (sessions.Permit, error) {
	return sessions.Permit{}, nil
}
func (l *chargeLedger) MarkDispatched(context.Context, string) error { return nil }
func (l *chargeLedger) ConfirmNonexecution(context.Context, string, int) error {
	return nil
}
func (l *chargeLedger) ObserveCooldown(context.Context, string, time.Time) error { return nil }
func (l *chargeLedger) ObserveCooldownClass(context.Context, string, string, adapter.Classification, time.Time) error {
	return nil
}
func (l *chargeLedger) Settle(context.Context, string, code.Usage) error { return nil }
func (l *chargeLedger) Abort(context.Context, string) error              { return nil }
func (l *chargeLedger) ObserveHealth(context.Context, string, code.HealthObservation) error {
	return nil
}
func (l *chargeLedger) DeactivateAccount(context.Context, string, string, time.Time) error {
	return nil
}
func (l *chargeLedger) ObserveAllowance(context.Context, string, code.Allowance) error {
	return nil
}
func (l *chargeLedger) ObserveAllowanceCharge(_ context.Context, attempt string, charge json.RawMessage) error {
	l.attempt, l.charge = attempt, charge
	return nil
}
func (l *chargeLedger) ObserveReference(context.Context, string, string) error { return nil }
func (l *chargeLedger) ObserveOutcome(context.Context, string, code.Outcome) error {
	return nil
}
func (l *chargeLedger) RecordRefusal(context.Context, code.Route, string, string, string) error {
	return nil
}

func TestCodeAttemptLastTerminalChargeWins(t *testing.T) {
	ledger := &chargeLedger{}
	attempt := &codeAttempt{attemptSpec: attemptSpec{forwarder: &Forwarder{ledger: ledger}, adapter: code.AdapterOpenCodeGo, permit: sessions.Permit{Attempt: code.Attempt{ID: "attempt-1"}}}}
	attempt.observe(t.Context(), code.Observation{Terminal: true, AllowanceCharge: json.RawMessage(`{"billing_source":"go","allowance":0.001}`)})
	terminal := json.RawMessage(`{"billing_source":"go","allowance":0.0021}`)
	attempt.observe(t.Context(), code.Observation{Terminal: true, AllowanceCharge: terminal})
	if string(ledger.charge) != string(terminal) {
		t.Fatalf("charge = %s, want the last terminal charge %s", ledger.charge, terminal)
	}
}
