package kernel

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
)

func (x *Call) freeRetainedControl() bool {
	return x.retainedAdmission != nil && x.retainedAdmission.Free
}

func (x *Call) unpricedRetainedControl() bool {
	return x.retainedAdmission == nil && !x.retained.Metered
}

func (x *Call) HousekeepingOperation(operation string) {
	x.operationOverride = operation
	x.retained = pinned.Operation{Use: pinned.RetainedHousekeeping, Tokenless: true}
}

func (x *Call) BeginRetainedResource(operation string) {
	x.operationOverride = operation
	x.mode = "unary"
	x.actor = "api_key_resource"
}

func (x *Call) BeginRetainedAction(operation, action string) {
	x.BeginRetainedResource(operation)
	x.retained = pinned.OperationForAction(action)
}

func (x *Call) BeginRetainedWork(operation string) {
	x.BeginRetainedResource(operation)
	x.retained = pinned.Operation{Use: pinned.RetainedNewWork, Metered: true}
}

func (x *Call) BeginRetainedUpload(operation string) {
	x.BeginRetainedResource(operation)
	x.retained = pinned.Operation{Use: pinned.RetainedNewWork, Tokenless: true}
}

func (x *Call) MarkRetainedDisplayChange() {
	x.retained = pinned.Operation{Use: pinned.RetainedHousekeeping}
}

func (x *Call) EstimateRetainedBody(bodyBytes int) {
	x.estimate = int64(bodyBytes)
}

func (x *Call) JoinLease(lease *admission.Lease) {
	if x.lease == nil {
		x.lease = lease
		return
	}
	x.lease.Join(lease)
}

func (x *Call) bindRetainedAdmission(p *Pin, plan pinned.AdmissionPlan) {
	x.retainedAdmission = &plan
	p.Attempt = plan.Attempt
}

func (s *Server) AdmitRetainedRequest(ctx context.Context, x *Call, a keyauthority.Authority, p *Pin, route *routing.Route, deferred bool) *fault.Error {
	admission, err := s.PrepareRetainedAdmission(x, p, deferred)
	if err != nil {
		return err
	}
	x.bindRetainedAdmission(p, admission)
	if err := s.ReserveState(ctx, x, a, time.Duration(route.OverallTimeout)*time.Millisecond); err != nil {
		return err
	}
	if _, err := s.reserveRetainedCost(ctx, x, p, route); err != nil {
		return err
	}
	return s.GateRetainedSlot(ctx, x, p, route)
}

func (s *Server) retainedPricing(x *Call) pinned.Pricing {
	if x.routingInputs == nil && s.deps.Runtime != nil {
		x.routingInputs = s.deps.Runtime.RoutingInputs()
	}
	return pinned.Pricing{Inputs: x.routingInputs, StartedAt: x.request.startedAt, Operation: x.OperationName()}
}

func (s *Server) PrepareRetainedAdmission(x *Call, p *Pin, deferred bool) (pinned.AdmissionPlan, *fault.Error) {
	if p.Provider.CredentialSource == "caller" {
		return pinned.AdmissionPlan{}, fault.PolicyUnavailable("unsupported_provider_credentials", "Retained resources require managed provider credentials.")
	}
	if deferred {
		current := x.authority.WithRequestContext(x.attribution, x.authority.EndUserDigest)
		if err := p.DeferredLimits(current, x.Route, s.currentView(), x.OperationName()); err != nil {
			return pinned.AdmissionPlan{}, err
		}
	}
	return p.Plan(s.retainedPricing(x), x.retained.Use, x.attemptBounds)
}

func (s *Server) reserveRetainedCost(ctx context.Context, x *Call, p *Pin, route *routing.Route) (quota.Bounds, *fault.Error) {
	s.refreshCommitments(x)
	bounds := x.attemptBounds(p.Attempt)
	if x.lease == nil || !x.costBudgeted(x.authority) || bounds.Cost.IsZero() && bounds.Charge.IsZero() {
		return bounds, nil
	}
	hold := x.holds.Including(bounds).Reservation(x.request.accountingID())
	return bounds, s.deps.Admission.GrowCost(ctx, x.lease, hold, time.Duration(route.OverallTimeout)*time.Millisecond)
}
