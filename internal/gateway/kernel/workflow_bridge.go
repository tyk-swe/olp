package kernel

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func (h workflowHost) CheckAuthority(ctx context.Context, route *routing.Route, toolsetID string) (*keyauthority.Authority, *fault.Error) {
	return h.server.core.sessions.checkWorkflowAuthority(ctx, h.call, route, toolsetID)
}

func (s *Sessions) checkWorkflowAuthority(ctx context.Context, x *Run, route *routing.Route, toolsetID string) (*keyauthority.Authority, *fault.Error) {
	authority, err := s.reauthenticateSession(ctx, x, x.model.workflow.Token)
	if errors.Is(err, release.ErrStaleAuthority) {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "authority_unavailable", "Key authority is unavailable; retry shortly.")
	}
	if err != nil || authority == nil || authority.ID != x.Caller.authority.ID || authority.DelegationAgentID != x.Caller.authority.DelegationAgentID || authority.DelegationMemberID != x.Caller.authority.DelegationMemberID || authority.DelegationPairDigest != x.Caller.authority.DelegationPairDigest {
		return nil, fault.AuthenticationError("invalid_api_key", "This API key is no longer authorized.")
	}
	if e := s.core.plan.keyAuthorizer(*authority)(x.Plan.named()); e != nil {
		return nil, e
	}
	if e := s.core.plan.keyAuthorizer(*authority)(route); e != nil {
		return nil, e
	}
	if !authority.AllowsEndUser(x.Caller.endUserDigest) || (authority.WorkloadIssuerID != nil && authority.EndUserDigest != x.Caller.endUserDigest) || !authority.AllowsAttribution(x.Caller.attribution) || !authority.AllowsClientIP(x.Identity.clientIP) {
		return nil, fault.PermissionError("permission_denied", "This API key no longer permits the request.")
	}
	if toolsetID != "" && (authority.ProjectID == nil || !authority.AllowsResource("tools", toolsetID, *authority.ProjectID, s.Now())) {
		return nil, fault.PermissionError("permission_denied", "This API key no longer permits the toolset.")
	}
	if failure := x.model.workflow.AuthorizeTools(*authority); failure != nil {
		return nil, failure
	}
	return authority, nil
}

func (s *Sessions) monitorWorkflowAuthority(ctx context.Context, x *Run, toolsetID string) (context.Context, func() *fault.Error) {
	route := x.Plan.Leg.Route
	return s.core.flow.MonitorAuthority(ctx, func(checkCtx context.Context) *fault.Error {
		_, err := s.checkWorkflowAuthority(checkCtx, x, route, toolsetID)
		return err
	})
}

func (s *Sessions) abandonDebit(ctx context.Context, x *Run) *fault.Error {
	err := s.core.flow.AbandonDebit(ctx, x.Accounting.sessionDebit)
	if err != nil {
		return err
	}
	x.Accounting.facts[len(x.Accounting.facts)-1].Execution = nil
	x.Accounting.sessionDebit = nil
	return nil
}

func (x *Run) workflowModelCost(attempt routing.Attempt) *fault.Error {
	if x.model.workflow == nil {
		return nil
	}
	if x.model.unary != nil {
		return x.model.workflow.ModelCostLimit(attempt, x.evidence(), nil)
	}
	demand := x.preparation().targets[attemptPreparationKey(attempt)].provider.demand
	return x.model.workflow.ModelCostLimit(attempt, x.evidence(), cmp.Or(demand, &routing.TokenDemand{}))
}

func (s *Inference) reserveWorkflowTokens(ctx context.Context, x *Run, current keyauthority.Authority) (*admission.Lease, *fault.Error) {
	applicable := x.admissionLimits(current)
	tokens := quota.KeyReservationEstimate(x.Input.estimate, s.core.plan.dispatchableAttempts(x))
	ttl := time.Duration(x.Plan.named().OverallTimeout) * time.Millisecond
	req := x.keyRequest(tokens, ttl, quota.CostReservation{})
	req.Exclude = keyauthority.Requests | keyauthority.Concurrency | keyauthority.Budgets
	return s.Admission.ReserveKey(ctx, applicable, req)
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
	x := newRun(requestMetadataForPruning(parent, body), wire.SystemOne,
		Principal{
			actor: parent.Caller.actor, keyID: parent.Caller.keyID, budgetGroupID: parent.Caller.budgetGroupID,
			authority: current, attribution: parent.Caller.attribution, endUserDigest: parent.Caller.endUserDigest, userID: parent.Caller.userID,
		},
		lineage{origin: usage.OriginClassifier, parent: parent.Identity.accountingID(), priority: parent.lineage.priority, internalModel: true},
		initialPlan{
			mode: "unary",
			plan: RoutePlan{authorize: parent.Plan.authorize, deadline: parent.Plan.deadline, Budget: attemptBudget{spent: parent.Plan.Budget.spent}, Leg: RouteLeg{Route: route}},
			model: modelInput{workflow: parent.model.workflow,
				unary: &unaryCall{source: source, dialect: codec, route: route.Slug}},
		})
	x.Accounting.facts = slices.Clone(parent.Accounting.facts)
	if problem := s.core.plan.prepareUnary(ctx, x); problem != nil {
		return nil, problem
	}
	x.Plan.primary = parent.Plan.named()
	priorFacts := len(x.Accounting.facts)
	stepCtx, cancel := x.RouteContext(ctx)
	defer cancel()
	x.Input.estimate = requestEstimate(x)
	lease, problem := s.reserveWorkflowTokens(stepCtx, x, x.Caller.authority)
	if problem != nil {
		return nil, problem
	}
	result := s.core.executor.runUnaryAttempts(stepCtx, x)
	quota.SettleKey(ctx, lease, x.Accounting.stepDispatched, x.Accounting.settledTokensFor(x.Accounting.facts[priorFacts:], x.Input.estimate), s.Log)
	parent.Accounting.facts, parent.Plan.Budget.spent = x.Accounting.facts, x.Plan.Budget.spent
	if result.Err != nil {
		if policy.Revision.OnError == guardrail.FailOpen && !x.Accounting.sessionDebit.Dispatched() && (result.Err.Code == "upstream_unavailable" || result.Err.Code == "gateway_timeout") {
			return nil, nil
		}
		return nil, result.Err
	}
	return result.Result.Body, nil
}

func requestMetadataForPruning(parent *Run, body []byte) incoming {
	return incoming{
		base: Identity{id: parent.Identity.id, durableID: parent.Identity.durableID, clientIP: parent.Identity.clientIP,
			startedAt: parent.Identity.startedAt, release: parent.Identity.release, delegationAssertion: parent.Identity.delegationAssertion},
		callerCredential: parent.callerCredential, body: &ingress.MeasuredBody{Decoded: int64(len(body))},
	}
}

type workflowHost struct {
	server *Inference
	call   *Run
}

func (h workflowHost) RunModel(ctx context.Context, parsed *wire.Request, authority keyauthority.Authority, emit func([]byte) error) workflow.Outcome {
	if emit != nil {
		h.call.model.generation.emit = emit
	}
	return *h.server.executeModelStep(ctx, h.call, parsed, authority)
}

func (h workflowHost) CurrentRoute() *routing.Route     { return h.call.Plan.Leg.Route }
func (h workflowHost) Evidence() quota.Evidence         { return h.call.evidence() }
func (h workflowHost) Inspection() guardeval.Inspection { return h.call.inspection() }

func (h workflowHost) TightenDeadline(deadline time.Time) {
	if h.call.Plan.deadline.IsZero() || deadline.Before(h.call.Plan.deadline) {
		h.call.Plan.deadline = deadline
	}
}

func (h workflowHost) CostBoundaries(authority keyauthority.Authority) keyauthority.CostBoundaries {
	return h.call.admissionLimits(authority).CostBoundaries()
}

func (s *Inference) WorkflowResolver() mcp.WorkflowResolver {
	if s == nil || !s.core.flow.Ready() {
		return nil
	}
	return s.core.flow.Tools
}

func (s *Inference) WorkflowCapability(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, surface string) *routing.WorkflowCapability {
	return mcp.DescribeReachableWorkflow(ctx, mcp.WorkflowDiscoveryInput{
		Resolver:  s.core.flow.Tools,
		Authority: authority,
		Release:   rel,
		Route:     route,
		Surface:   surface,
		Available: s.core.flow.Ready(),
		Now:       s.Now(),
	})
}
