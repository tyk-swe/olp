package kernel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operationregistry"
	"github.com/tyk-swe/olp/internal/domain/operations/decision"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type WorkflowRunStore = workflowRunStore
type WorkflowToolRunner = workflowToolRunner
type WorkflowTool = workflowTool

func (s *Server) workflowEngine() *workflowEngineState {
	var session *debits.Session
	var settle func(context.Context, *usage.Event, int) ([]limits.Snapshot, error)
	if s.deps.Debits != nil {
		session = s.deps.Debits.Session
		settle = s.deps.Debits.SettleWorkflow
	}
	return &workflowEngineState{
		MaxBodyBytes:     s.Config.MaxBodyBytes,
		MaxEventBytes:    s.Config.MaxEventBytes,
		MaxResponseBytes: s.Config.MaxResponseBytes,
		Runs:             s.deps.WorkflowRuns,
		Tools:            s.deps.WorkflowTools,
		Debits:           session,
		SettleWorkflow:   settle,
		Admission:        s.deps.Admission,
		Log:              s.Log,
		Now:              s.Now,
	}
}

func (s *Server) workflowAuthority(ctx context.Context, x *Call, route *routing.Route, toolsetID string) (*keyauthority.Authority, *fault.Error) {
	authority, err := s.reauthenticateSession(ctx, x, x.workflow.Token)
	if errors.Is(err, release.ErrStaleAuthority) {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "authority_unavailable", "Key authority is unavailable; retry shortly.")
	}
	if err != nil || authority == nil || authority.ID != x.authority.ID || authority.DelegationAgentID != x.authority.DelegationAgentID || authority.DelegationMemberID != x.authority.DelegationMemberID || authority.DelegationPairDigest != x.authority.DelegationPairDigest {
		return nil, fault.AuthenticationError("invalid_api_key", "This API key is no longer authorized.")
	}
	if e := s.keyAuthorizer(*authority)(x.named()); e != nil {
		return nil, e
	}
	if e := s.keyAuthorizer(*authority)(route); e != nil {
		return nil, e
	}
	if !authority.AllowsEndUser(x.endUserDigest) || (authority.WorkloadIssuerID != nil && authority.EndUserDigest != x.endUserDigest) || !authority.AllowsAttribution(x.attribution) || !authority.AllowsClientIP(x.request.clientIP) {
		return nil, fault.PermissionError("permission_denied", "This API key no longer permits the request.")
	}
	if toolsetID != "" && (authority.ProjectID == nil || !authority.AllowsResource("tools", toolsetID, *authority.ProjectID, s.Now())) {
		return nil, fault.PermissionError("permission_denied", "This API key no longer permits the toolset.")
	}
	for _, tool := range x.workflow.Tools {
		if tool.ToolsetID == "" && tool.Definition.Alias == workflowRecoveryToolName {
			continue
		}
		if err := s.deps.WorkflowTools.AuthorizeWorkflowTool(*authority, tool); err != nil {
			return nil, workflowError(err)
		}
	}
	return authority, nil
}

func (s *Server) monitorWorkflowAuthority(ctx context.Context, x *Call, toolsetID string) (context.Context, func() *fault.Error) {
	route := x.Route
	return s.workflowEngine().MonitorAuthority(ctx, func(checkCtx context.Context) *fault.Error {
		_, err := s.workflowAuthority(checkCtx, x, route, toolsetID)
		return err
	})
}

func (s *Server) settleWorkflowModelAttempt(ctx context.Context, x *Call, fact events.AttemptFact) *fault.Error {
	if x.request.release == nil || x.request.release.Snapshot() == nil {
		s.markSessionUnknown(ctx, x)
		if s.Log != nil {
			s.Log.Warn("workflow model attempt settlement failed", "error", "workflow release is unavailable")
		}
		return fault.ServerError(http.StatusServiceUnavailable, "debit_ledger_unavailable", "The workflow model attempt could not be settled.")
	}
	completedAt := s.Now()
	envelope := events.Envelope{
		SpanContext: x.request.trace.SpanContext(),
		RequestID:   x.request.id, AccountingID: x.request.accountingID(), ClientIP: x.request.clientIP,
		Actor: x.actor, KeyID: x.keyID, EndUserDigest: x.endUserDigest, BudgetGroupID: x.budgetGroupID,
		AgentPrincipalID: x.authority.DelegationAgentID, MemberPrincipalID: x.authority.DelegationMemberID, DelegationPairDigest: x.authority.DelegationPairDigest,
		Attribution: x.attribution, UserID: x.userID, Family: string(x.family), Mode: x.mode,
		Operation: x.OperationName(), Surface: x.surfaceName(), Route: x.named().Slug,
		RouteRevisionID: x.named().RevisionID, Status: fact.Status, StartedAt: x.request.startedAt,
		CompletedAt: completedAt, Duration: completedAt.Sub(x.request.startedAt), Attempts: x.facts,
		RuntimeGenerationID: x.request.release.Snapshot().Generation().ID, ReleaseSequence: x.request.release.Sequence,
	}
	return s.workflowEngine().SettleModelAttempt(ctx, envelope, func() { s.markSessionUnknown(ctx, x) })
}

func (s *Server) abandonWorkflowDebit(ctx context.Context, x *Call) *fault.Error {
	err := s.workflowEngine().AbandonDebit(ctx, x.sessionDebit.id, x.sessionDebit.claim, x.sessionDebit.dispatched, func() {
		s.markSessionUnknown(ctx, x)
	})
	if err != nil {
		return err
	}
	x.facts[len(x.facts)-1].Execution = nil
	x.sessionDebit = nil
	return nil
}

func (x *Call) workflowModelCost(attempt routing.Attempt) *fault.Error {
	if x.workflow == nil || x.generation.runLimits.MaxRunCost == nil {
		return nil
	}
	var output *int64
	if x.unary == nil {
		output = x.preparation().attemptEvidence(attempt).output
	}
	return workflowModelCostLimit(x.workflow, x.generation.runLimits, x.Snapshot(), attempt, x.settledCost(), output, x.unary != nil)
}

func (s *Server) runPruningDecision(ctx context.Context, parent *Call, route *routing.Route, current keyauthority.Authority, policy guardrails.TypeSafePolicy, body []byte) ([]byte, *fault.Error) {
	codec, ok := operationregistry.Lookup(decision.SystemOne)
	if !ok {
		return nil, guardrailError(guardrails.ErrSurface)
	}
	source, err := unary.Parse(decision.SystemOne, body, int(s.Config.MaxBodyBytes))
	if err != nil {
		if policy.Revision.OnError == guardrailpolicy.FailOpen {
			return nil, nil
		}
		return nil, guardrailError(err)
	}
	x := newCall(requestMetadataForPruning(parent, body), wire.SystemOne,
		callIdentity{
			actor: parent.actor, keyID: parent.keyID, budgetGroupID: parent.budgetGroupID,
			authority: current, attribution: parent.attribution, endUserDigest: parent.endUserDigest, userID: parent.userID,
		},
		callLineage{origin: usage.OriginClassifier, parent: parent.request.accountingID(), priority: parent.priority, internalModel: true},
		callWork{
			mode: "unary", authorize: parent.authorize,
			deadline: parent.deadline, callBudget: callBudget{spent: parent.spent}, facts: slices.Clone(parent.facts),
			routeLeg: routeLeg{Route: route}, workflow: parent.workflow,
			generation: generationCall{runLimits: parent.generation.runLimits},
			unary:      &unaryCall{source: source, dialect: codec, route: route.Slug, surface: wire.SystemOne.Surface()},
		})
	if problem := s.prepareUnary(ctx, x); problem != nil {
		return nil, problem
	}
	x.primary = parent.named()
	priorFacts := len(x.facts)
	stepCtx, cancel := x.routeContext(ctx)
	defer cancel()
	x.estimate = requestEstimate(x)
	authority := cacheAuthority(x.AdmissionAuthority(x.authority), false, true, false)
	lease, problem := s.deps.Admission.ReserveKeyCosted(stepCtx, &authority, x.clientSurface(), quota.KeyReservationEstimate(x.estimate, s.dispatchableAttempts(x)), time.Duration(x.named().OverallTimeout)*time.Millisecond, quota.CostReservation{}, x.limitRoute())
	if problem != nil {
		return nil, problem
	}
	result := runAttempts(stepCtx, s, x, attemptAdapter[unary.Result]{demand: x.attemptDemand, dispatch: func(attemptCtx context.Context, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, unary.Result, *AttemptFailure) {
		return s.unaryAttempt(attemptCtx, x, attempt, provider, slot, fact)
	}})
	quota.SettleKey(ctx, lease, x.stepDispatched, x.settledTokensFor(x.facts[priorFacts:], x.estimate), s.Log)
	parent.facts, parent.spent = x.facts, x.spent
	if result.err != nil {
		if policy.Revision.OnError == guardrailpolicy.FailOpen && (x.sessionDebit == nil || !x.sessionDebit.dispatched) && (result.err.Code == "upstream_unavailable" || result.err.Code == "gateway_timeout") {
			return nil, nil
		}
		return nil, result.err
	}
	return result.result.Body, nil
}

func requestMetadataForPruning(parent *Call, body []byte) request {
	return request{id: parent.request.id, durableID: parent.request.durableID, minted: parent.request.minted,
		clientIP: parent.request.clientIP, startedAt: parent.request.startedAt, release: parent.request.release,
		delegationAssertion: parent.request.delegationAssertion, callerCredential: parent.request.callerCredential,
		body: &ingress.MeasuredBody{Decoded: int64(len(body))}}
}

func workflowStepOutcome(out *Outcome) workflowStepOutcomeResult {
	return workflowStepOutcomeResult{Completion: out.Completion, Approval: out.approval, Err: out.Err, Committed: out.Committed, Cancelled: out.Cancelled}
}

func (x *Call) workflowModelCostKnown() bool {
	_, known := x.responseCost()
	return known
}

func (x *Call) workflowHasUncertainFacts() bool {
	return slices.ContainsFunc(x.facts, func(fact events.AttemptFact) bool {
		return fact.BillingUncertain && !fact.UsageObserved
	})
}

func (x *Call) workflowResponseMCPContractCertified() bool {
	if len(x.facts) == 0 {
		return false
	}
	provider, ok := x.Snapshot().FindProvider(x.facts[len(x.facts)-1].ProviderID)
	return ok && responseMCPContractCertified(provider)
}

func (x *Call) updateWorkflowDeadline(deadline time.Time) {
	if x.deadline.IsZero() || deadline.Before(x.deadline) {
		x.deadline = deadline
	}
}

func (x *Call) inspectWorkflowGuardrailInput(ctx context.Context, doc oif.Document, recoverable bool) (oif.Document, []guardrails.Segment, error) {
	if recoverable {
		x.guard.ctx = ctx
	}
	return x.inspectGuardrailInputWithRecovery(ctx, doc, recoverable)
}
