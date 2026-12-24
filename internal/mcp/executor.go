package mcp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type ToolAuthority interface {
	AuthorizeMCPTool(authority.Authority, string, string, string, string, string) error
	AdmitTaskCapabilityAttempt(context.Context, authority.Authority, string, string, string, *string, string) error
	VerifyEntraUser(context.Context, string, authority.Authority, string, string) (workload.UserAssertion, error)
}

type GrantResolver interface {
	Resolve(context.Context, authority.Authority, routing.MCPToolsetTool) ([]byte, error)
	ResolveEntra(context.Context, authority.Authority, routing.MCPToolsetTool, workload.UserAssertion) ([]byte, error)
	Delegate(context.Context, authority.Authority, routing.MCPToolsetTool) ([]byte, error)
	CheckGrant(context.Context, authority.Authority, routing.MCPToolsetTool) error
}

type Ledger interface {
	Reserve(ctx context.Context, in accounting.ReserveInput) (accounting.ReserveResult, error)
	MarkDispatched(ctx context.Context, reservation *accounting.Reservation, evidence accounting.AttemptEvidence) error
	ReleaseUndispatched(ctx context.Context, reservation *accounting.Reservation) error
	RefuseUndispatched(ctx context.Context, reservation *accounting.Reservation, evidence accounting.AttemptEvidence) error
	MarkUnknown(ctx context.Context, reservation *accounting.Reservation, evidence accounting.AttemptEvidence) error
	Settle(ctx context.Context, reservation *accounting.Reservation, evidence accounting.AttemptEvidence) error
}

type ExecutorOptions struct {
	Authority   ToolAuthority
	Grants      GrantResolver
	Connect     upstream.Dial
	Ledger      Ledger
	Limiter     RateLimiter
	Auth        *secrets.AuthKey
	Log         *slog.Logger
	Credentials func(context.Context, string) ([]byte, error)
	Guardrails  func(context.Context, GuardrailEvaluation) (guardrails.Result, error)
	Now         func() time.Time
}

type Executor struct {
	authority   ToolAuthority
	grants      GrantResolver
	connect     upstream.Dial
	ledger      Ledger
	limiter     RateLimiter
	auth        *secrets.AuthKey
	log         *slog.Logger
	credentials func(context.Context, string) ([]byte, error)
	guardrails  func(context.Context, GuardrailEvaluation) (guardrails.Result, error)
	now         func() time.Time
	results     *resultCache
}

func NewExecutor(options ExecutorOptions) *Executor {
	now := func() func() time.Time {
		if options.Now != nil {
			return options.Now
		}
		return time.Now
	}()
	return &Executor{
		authority: options.Authority, grants: options.Grants, connect: options.Connect,
		ledger: options.Ledger, limiter: options.Limiter, auth: options.Auth, log: options.Log,
		credentials: options.Credentials, guardrails: options.Guardrails, now: now,
		results: &resultCache{entries: make(map[string]retainedResult)},
	}
}

func (s *Executor) available() bool {
	return s != nil && s.authority != nil && s.ledger != nil && s.auth != nil && s.connect != nil
}
func (s *Executor) finishLeases(ctx context.Context, leases []*admission.Lease, dispatched bool) {
	if len(leases) == 0 {
		return
	}
	finish := func(ctx context.Context) error { return admission.RefundAll(ctx, leases...) }
	action := "refund"
	if dispatched {
		finish = func(ctx context.Context) error { return admission.SettleUsageAll(ctx, nil, leases...) }
		action = "settle"
	}
	if err := finish(ctx); err != nil {
		s.log.Warn("tool rate lease "+action+" failed, retrying once", "error", err)
		if retryErr := finish(ctx); retryErr != nil {
			s.log.Warn("tool rate lease "+action+" failed after retry", "error", retryErr)
		}
	}
}

func (s *Executor) release(reservation *accounting.Reservation) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.ledger.ReleaseUndispatched(ctx, reservation)
}

func (s *Executor) toolInputDigest(arguments json.RawMessage) string {
	return hex.EncodeToString(s.auth.Digest(secrets.ToolInputDigest, string(arguments)))
}
func executeCallIDFailure(callID string) *Failure {
	if callID == "" {
		return failureCallIDRequired
	}
	if !validCallID(callID) {
		return failureCallIDInvalid
	}
	return nil
}
