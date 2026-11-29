package codeforward

import (
	"context"
	"encoding/json"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
	"github.com/tyk-swe/olp/internal/codemode/codeclient"
	"github.com/tyk-swe/olp/internal/codesessions"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/routing"
)

type StatusReader interface {
	Models(context.Context, codemode.Route, string) (codeclient.Offers, error)
	ThreadStatus(context.Context, codemode.Route, string, codemode.Identity, time.Time) (codemode.ThreadStatus, error)
}

type Admitter interface {
	Admit(context.Context, codesessions.Admission) (codesessions.Permit, error)
	BindConnection(context.Context, codemode.Route, string, codemode.Identity, string, []string) (codesessions.Permit, error)
	MarkDispatched(context.Context, string) error
	ConfirmNonexecution(context.Context, string, int) error
	Settle(context.Context, string, codemode.Usage) error
	Abort(context.Context, string) error
}

type Observer interface {
	ObserveCooldown(context.Context, string, time.Time) error
	ObserveCooldownClass(context.Context, string, string, codeadapter.Classification, time.Time) error
	ObserveHealth(context.Context, string, codemode.HealthObservation) error
	ObserveAllowance(context.Context, string, codemode.Allowance) error
	ObserveAllowanceCharge(context.Context, string, json.RawMessage) error
	ObserveReference(context.Context, string, string) error
	ObserveOutcome(context.Context, string, codemode.Outcome) error
	RecordRefusal(context.Context, codemode.Route, string, string, string) error
}

type PaidLedger interface {
	ResolvePaidFallback(context.Context, codesessions.Admission, keyauthority.Authority) (*codemode.Operation, error)
	ResolvePaidModel(context.Context, codesessions.Admission, keyauthority.Authority) (codemode.Operation, error)
	AdmitPaid(context.Context, codesessions.PaidAdmission) (codesessions.PaidPermit, error)
}

type Ledger interface {
	StatusReader
	Admitter
	Observer
	PaidLedger
}

type Authorizer interface {
	AuthorizeCode(context.Context, routing.Configuration, codemode.Account, codemode.Dispatch) (codemode.Authorization, error)
}

type ResearchAuthorizer interface {
	AuthorizeResearch(context.Context, routing.Configuration, codemode.Account, string) (codemode.Authorization, error)
}

type ResearchLedger interface {
	AuthorizeResearch(context.Context, codemode.Route, string, string) (keyauthority.Authority, codemode.Account, error)
	ResearchSession(context.Context, string, codemode.ResearchSessionBinding) (string, error)
	CreateResearchSession(context.Context, codemode.ResearchSessionBinding, string) (string, error)
	DeleteResearchSession(context.Context, string, string) error
}
