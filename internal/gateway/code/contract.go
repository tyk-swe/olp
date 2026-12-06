package code

import (
	"context"
	"encoding/json"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

type StatusReader interface {
	Models(context.Context, code.Route, string) (client.Offers, error)
	ThreadStatus(context.Context, code.Route, string, code.Identity, time.Time) (code.ThreadStatus, error)
}

type Admitter interface {
	Admit(context.Context, sessions.Admission) (sessions.Permit, error)
	BindConnection(context.Context, code.Route, string, code.Identity, string, []string) (sessions.Permit, error)
	MarkDispatched(context.Context, string) error
	ConfirmNonexecution(context.Context, string, int) error
	Settle(context.Context, string, code.Usage) error
	Abort(context.Context, string) error
}

type Observer interface {
	ObserveCooldown(context.Context, string, time.Time) error
	ObserveCooldownClass(context.Context, string, string, adapter.Classification, time.Time) error
	ObserveHealth(context.Context, string, code.HealthObservation) error
	ObserveAllowance(context.Context, string, code.Allowance) error
	ObserveAllowanceCharge(context.Context, string, json.RawMessage) error
	ObserveReference(context.Context, string, string) error
	ObserveOutcome(context.Context, string, code.Outcome) error
	RecordRefusal(context.Context, code.Route, string, string, string) error
}

type PaidLedger interface {
	ResolvePaidFallback(context.Context, sessions.Admission, authority.Authority) (*code.Operation, error)
	ResolvePaidModel(context.Context, sessions.Admission, authority.Authority) (code.Operation, error)
	AdmitPaid(context.Context, sessions.PaidAdmission) (sessions.PaidPermit, error)
}

type Ledger interface {
	StatusReader
	Admitter
	Observer
	PaidLedger
}

type Authorizer interface {
	AuthorizeCode(context.Context, routing.Configuration, code.Account, code.Dispatch) (code.Authorization, error)
}

type ResearchAuthorizer interface {
	AuthorizeResearch(context.Context, routing.Configuration, code.Account, string) (code.Authorization, error)
}

type ResearchLedger interface {
	AuthorizeResearch(context.Context, code.Route, string, string) (authority.Authority, code.Account, error)
	ResearchSession(context.Context, string, code.ResearchSessionBinding) (string, error)
	CreateResearchSession(context.Context, code.ResearchSessionBinding, string) (string, error)
	DeleteResearchSession(context.Context, string, string) error
}
