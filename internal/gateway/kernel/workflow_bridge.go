package kernel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func (s *Server) workflowEngine() *workflow.Engine {
	var session *debits.Session
	var settle func(context.Context, *usage.Event, int) ([]limits.Snapshot, error)
	if s.deps.Debits != nil {
		session = s.deps.Debits.Session
		settle = s.deps.Debits.SettleWorkflow
	}
	return &workflow.Engine{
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

func (h workflowHost) CheckAuthority(ctx context.Context, route *routing.Route, toolsetID string) (*keyauthority.Authority, *fault.Error) {
	s, x := h.server, h.call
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
		if tool.ToolsetID == "" && tool.Definition.Alias == workflow.RecoveryToolName {
			continue
		}
		if err := s.deps.WorkflowTools.AuthorizeWorkflowTool(*authority, tool); err != nil {
			return nil, workflow.ToolError(err)
		}
	}
	return authority, nil
}

func (s *Server) monitorWorkflowAuthority(ctx context.Context, x *Call, toolsetID string) (context.Context, func() *fault.Error) {
	route := x.Route
	return s.workflowEngine().MonitorAuthority(ctx, func(checkCtx context.Context) *fault.Error {
		_, err := (workflowHost{s, x}).CheckAuthority(checkCtx, route, toolsetID)
		return err
	})
}

func (h workflowHost) settleModelAttempt(ctx context.Context, fact events.AttemptFact) *fault.Error {
	s, x := h.server, h.call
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

func (h workflowHost) abandonDebit(ctx context.Context) *fault.Error {
	s, x := h.server, h.call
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
	return workflow.ModelCostLimit(x.workflow, x.generation.runLimits, x.Snapshot(), attempt, x.settledCost(), output, x.unary != nil)
}

func (h workflowHost) RunDecision(ctx context.Context, route *routing.Route, current keyauthority.Authority, policy guardrails.TypeSafePolicy, body []byte) ([]byte, *fault.Error) {
	s, parent := h.server, h.call
	codec, ok := registry.Lookup(string(wire.SystemOne))
	if !ok {
		return nil, fault.Guardrail(guardrails.ErrSurface)
	}
	source, err := unary.Parse(string(wire.SystemOne), body, int(s.Config.MaxBodyBytes))
	if err != nil {
		if policy.Revision.OnError == guardrail.FailOpen {
			return nil, nil
		}
		return nil, fault.Guardrail(err)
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
	stepCtx, cancel := x.RouteContext(ctx)
	defer cancel()
	x.estimate = requestEstimate(x)
	authority := quota.FilterAuthorityLimits(x.AdmissionAuthority(x.authority), quota.LimitFilter{Tokens: true})
	lease, problem := s.deps.Admission.ReserveKeyCosted(stepCtx, &authority, x.clientSurface(), quota.KeyReservationEstimate(x.estimate, s.dispatchableAttempts(x)), time.Duration(x.named().OverallTimeout)*time.Millisecond, quota.CostReservation{}, x.limitRoute())
	if problem != nil {
		return nil, problem
	}
	result := s.runUnaryAttempts(stepCtx, x)
	quota.SettleKey(ctx, lease, x.stepDispatched, x.settledTokensFor(x.facts[priorFacts:], x.estimate), s.Log)
	parent.facts, parent.spent = x.facts, x.spent
	if result.err != nil {
		if policy.Revision.OnError == guardrail.FailOpen && (x.sessionDebit == nil || !x.sessionDebit.dispatched) && (result.err.Code == "upstream_unavailable" || result.err.Code == "gateway_timeout") {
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

type workflowHost struct {
	server *Server
	call   *Call
}

func (x *Call) workflowRequest() workflow.Request {
	return workflow.Request{
		Family: x.family, Parsed: x.generation.parsed, Named: x.named(), Snapshot: x.Snapshot(),
		Release: x.request.release, Authority: x.authority, Attribution: x.attribution,
		AccountingID: x.request.accountingID(), StartedAt: x.request.startedAt, Recovery: &x.workflowRecovery,
		RunLimits: x.generation.runLimits, CallerLimits: x.generation.callerRunLimits, Toolsets: x.generation.toolsets,
		State: x.workflow,
	}
}

func (h workflowHost) RunModel(ctx context.Context, parsed *wire.Request, authority keyauthority.Authority, emit func([]byte) error) workflow.Outcome {
	if emit != nil {
		h.call.generation.emit = emit
	}
	out := h.server.executeModelStep(ctx, h.call, parsed, authority)
	return workflow.Outcome{Completion: out.Completion, Approval: out.approval, Err: out.Err, Committed: out.Committed, Cancelled: out.Cancelled}
}

func (h workflowHost) CurrentRoute() *routing.Route { return h.call.Route }
func (h workflowHost) SettledCost() rates.Cost      { return h.call.settledCost() }
func (h workflowHost) ResponseMCPContractCertified() bool {
	x := h.call
	if len(x.facts) == 0 {
		return false
	}
	provider, ok := x.Snapshot().FindProvider(x.facts[len(x.facts)-1].ProviderID)
	return ok && workflow.ResponseMCPContractCertified(provider)
}
func (h workflowHost) TightenDeadline(deadline time.Time) {
	if h.call.deadline.IsZero() || deadline.Before(h.call.deadline) {
		h.call.deadline = deadline
	}
}

func (h workflowHost) RecordGuardrails(decisions []guardrail.Evidence) {
	h.call.guard.record(decisions)
}

func (h workflowHost) InspectInput(ctx context.Context, doc oif.Document, recoverable bool) (oif.Document, []guardrails.Segment, error) {
	if recoverable {
		h.call.guard.ctx = ctx
	}
	return h.call.inspectGuardrailInputWithRecovery(ctx, doc, recoverable)
}

func (h workflowHost) CostBoundaries(authority keyauthority.Authority) keyauthority.CostBoundaries {
	return h.call.AdmissionAuthority(authority).CostBoundaries(h.call.limitRoute())
}

func (h workflowHost) Guardrails() *guardrails.Engine { return h.call.guard.engine }

func (h workflowHost) ModelCostKnown() bool {
	_, known := h.call.responseCost()
	return known && !slices.ContainsFunc(h.call.facts, func(fact events.AttemptFact) bool {
		return fact.BillingUncertain && !fact.UsageObserved
	})
}
