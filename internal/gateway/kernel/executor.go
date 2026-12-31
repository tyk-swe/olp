package kernel

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

// Failure classes shared with the routing retry taxonomy fixture. Upstream
// exchanges are classified by internal/upstream.
const (
	ClassSuccess           = events.ClassSuccess
	ClassConnect           = string(upstream.Connect)
	ClassTimeout           = string(upstream.Timeout)
	classRateLimit         = string(upstream.RateLimit)
	ClassUpstreamServer    = string(upstream.ServerError)
	ClassUpstreamClient    = string(upstream.ClientError)
	ClassCredential        = string(upstream.Credential)
	ClassProtocol          = string(upstream.Protocol)
	classPolicy            = "policy"
	ClassCancelled         = string(upstream.Cancelled)
	ClassAmbiguous         = string(upstream.Ambiguous)
	ClassLimitsUnavailable = "limits_unavailable"
	classContextWindow     = string(upstream.ContextWindow)
	classContentFilter     = string(upstream.ContentFilter)
	classBudget            = "budget"
	classGuardrailBlocked  = routing.FallbackGuardrailBlocked
)

const operationGeneration = "generation"

const (
	MaxStreamDuration = time.Hour
	ErrorBodyLimit    = 64 * 1024
)

// redacted removes this execution's applied credentials from every field of a
// provider error before it can reach a client, a log, or accounting.
func (x *Accounting) redacted(e *wire.UpstreamError) *wire.UpstreamError {
	return e.Redact(x.sensitive.Redact)
}

// usage is the metering evidence the request ends with: the usage of the
// attempt that served it, which is the last one recorded.
func (x *Accounting) usage() *wire.Usage {
	if len(x.facts) == 0 {
		return nil
	}
	return x.facts[len(x.facts)-1].Usage
}

// delivered records when the first byte of the response payload reached the
// client. Later deliveries keep the first one.
func (x *Run) Delivered(at time.Time) {
	if x.Accounting.firstByte == nil {
		elapsed := at.Sub(x.Identity.startedAt)
		x.Accounting.firstByte = &elapsed
	}
}

// outcome is the terminal result of the attempt loop.
type Outcome = workflow.Outcome

// dispatchableAttempts returns the most attempts this request can hand to a
// provider, capped by its requested budget. Each target may be tried through
// each of its usable credential slots, including bounded same-slot retries.
func (s *Planner) dispatchableAttempts(x *Run) int {
	remaining := x.Plan.Leg.budget - x.Plan.Budget.spent
	n := 0
	for _, attempt := range x.Plan.Leg.attempts {
		if n >= remaining {
			break
		}
		n += s.dispatchCount(x, attempt, remaining-n)
	}
	if x.mayLeaveRoute() {
		// Fallback and delegating routes may spend the rest of the budget.
		return max(n, x.Plan.Budget.allowance-x.Plan.Budget.spent)
	}
	return n
}

func (s *Planner) dispatchCount(x *Run, attempt routing.Attempt, remaining int) int {
	provider, ok := x.attemptProvider(attempt)
	if !ok {
		return 0
	}
	slots := provider.Slots
	switch {
	case x.Bindings.pinnedSlot != nil:
		slots = []routing.Slot{*x.Bindings.pinnedSlot}
	case attempt.Slots != nil:
		slots = routing.ArrangeSlots(slots, attempt.Slots)
	}
	repeats := retryDispatches(x.Plan.Leg.Route)
	count := 0
	for i := range slots {
		if s.slotAvailable(x, attempt, &provider, &slots[i]) {
			count += repeats
			if count >= remaining {
				return remaining
			}
		}
	}
	return count
}

// retryDispatches bounds one slot's dispatches across the route's retry rules.
func retryDispatches(route *routing.Route) int {
	retries := 0
	for _, rule := range route.Retry {
		retries = max(retries, rule.MaxRetries)
	}
	return 1 + retries
}

type AttemptFailure struct {
	class        string
	Status       int
	committed    bool
	retryAfter   time.Duration
	upstream     *wire.UpstreamError
	Acceptance   upstream.Acceptance // what the exchange established about the upstream's work
	accepted     bool                // a successful response began, even if its result could not be metered
	overall      bool                // the route deadline, not the attempt deadline, expired
	dispatched   bool                // the request reached the upstream before the failure
	quota        string              // a quota this gateway enforces rejected the attempt
	model        string              // upstream model whose per-model quota rejected the attempt
	dimension    limits.Dimension    // the exhausted dimension of that quota, when it named one
	contractCode string              // safe runtime interaction guard violation
	policyCode   string              // local output guardrail refusal after upstream completion
	noRetry      bool                // outcome uncertainty must not suggest client retries
	// credentialRefused survives ambiguity so a grant can refresh without
	// allowing this attempt to fail over.
	credentialRefused bool
	// aggregateTooLarge reports a forced stream whose non-streaming result
	// exceeded the response size limit.
	aggregateTooLarge bool
	// faultErr carries an explicit client-facing fault (such as a per-model 429
	// limit exhaustion) when a quota refusal identifies a specific boundary.
	faultErr *fault.Error
}

type AttemptFailureSpec struct {
	Class      string
	Status     int
	Committed  bool
	RetryAfter time.Duration
	Upstream   *wire.UpstreamError
	Acceptance upstream.Acceptance
	Accepted   bool
	Overall    bool
	Dispatched bool
}

func NewAttemptFailure(spec AttemptFailureSpec) *AttemptFailure {
	return &AttemptFailure{
		class:      spec.Class,
		Status:     spec.Status,
		committed:  spec.Committed,
		retryAfter: spec.RetryAfter,
		upstream:   spec.Upstream,
		Acceptance: spec.Acceptance,
		accepted:   spec.Accepted,
		overall:    spec.Overall,
		dispatched: spec.Dispatched,
	}
}

func (f *AttemptFailure) Class() string    { return f.class }
func (f *AttemptFailure) Committed() bool  { return f.committed }
func (f *AttemptFailure) Dispatched() bool { return f.dispatched }
func (f *AttemptFailure) Quota() string    { return f.quota }
func (f *AttemptFailure) RejectedWithoutWork() bool {
	if f == nil {
		return false
	}
	if f.Acceptance == upstream.NotSent {
		return true
	}
	if f.Acceptance != upstream.Terminal || f.accepted {
		return false
	}
	switch f.Status {
	case 400, 401, 403, 404, 405, 413, 415, 422, 429:
		return true
	}
	return false
}

// BillingUncertain reports whether the upstream may have served and billed
// work this attempt cannot account for. Anything already delivered to the
// client was served, and work the upstream may hold is what its acceptance
// leaves unresolved. A successful response may be billable even when its
// result is terminal but unreadable. A stated rejection costs nothing, a 5xx
// may have done the work its status denied, and a failure that never left this
// gateway is free. Exchange evidence, not the class, decides: a declared rule
// changes how the failure is routed, never what was billed. A failure built
// without classified evidence falls back to its class.
func (f *AttemptFailure) BillingUncertain() bool {
	if f.committed || f.accepted {
		return true
	}
	if f.Acceptance != "" {
		return f.Acceptance.Unresolved()
	}
	switch f.class {
	case classRateLimit, ClassUpstreamClient, ClassCredential, classContextWindow, classContentFilter:
		return false
	}
	return f.dispatched
}

func (f *AttemptFailure) Fault() (result *fault.Error) {
	defer func() {
		if result != nil && result.Status >= 500 && f.noRetry {
			result.NoRetry = true
		}
		if f.committed && f.upstream != nil && result != nil && result.Status > 0 &&
			f.contractCode == "" && f.policyCode == "" && !f.aggregateTooLarge {
			if f.upstream.Code != "" {
				result.Code = f.upstream.Code
			}
			if f.upstream.Message != "" {
				result.Message = f.upstream.Message
			}
			if f.upstream.Param != "" {
				param := f.upstream.Param
				result.Param = &param
			}
		}
	}()
	if f.faultErr != nil {
		return f.faultErr
	}
	if f.contractCode != "" {
		return fault.ServerError(http.StatusBadGateway, f.contractCode, "The provider result did not satisfy the admitted interaction contract.")
	}
	if f.policyCode == string(guardrails.ErrSurface) {
		return fault.Guardrail(guardrails.ErrSurface)
	}
	if f.policyCode != "" {
		message := "The provider result was blocked by the route's guardrails."
		if f.policyCode == "policy_conflict" {
			message = "The route's guardrails cannot inspect this provider result."
		}
		return fault.InvalidRequest(f.policyCode, message, nil)
	}
	if f.aggregateTooLarge {
		return fault.ServerError(http.StatusBadGateway, "upstream_response_too_large", "The upstream streamed a result larger than the gateway's response size limit for a non-streaming request; request a streaming response instead.")
	}
	switch f.class {
	case ClassLimitsUnavailable:
		return quota.LimitsUnavailable()
	case ClassAmbiguous:
		err := fault.ServerError(http.StatusBadGateway, "ambiguous_upstream_result", "The upstream provider may have applied this request; its result could not be confirmed.")
		err.NoRetry = f.noRetry
		return err
	case ClassCancelled:
		return &fault.Error{Status: 0, Code: "client_cancelled", Message: "The client went away."}
	case ClassTimeout:
		return fault.ServerError(http.StatusGatewayTimeout, "gateway_timeout", "The upstream provider did not respond within the configured deadline.")
	case ClassConnect:
		return fault.ServerError(http.StatusBadGateway, "upstream_unavailable", "The upstream provider could not be reached.")
	case classRateLimit:
		// A quota this gateway enforces was never the upstream's decision, and
		// saying so would send the caller looking at the wrong system.
		switch f.quota {
		case quota.Connection:
			return &fault.Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "The provider connection " + f.exceededLimit() + " was exceeded.", RetryAfter: f.retryAfter}
		case quota.Slot:
			return &fault.Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "The provider credential " + f.exceededLimit() + " was exceeded.", RetryAfter: f.retryAfter}
		case quota.SharedGroup:
			return &fault.Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "The shared provider token quota " + f.exceededLimit() + " was exceeded.", RetryAfter: f.retryAfter}
		}
		return &fault.Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "upstream_rate_limit", Message: "The upstream provider is rate limiting requests.", RetryAfter: f.retryAfter}
	case classBudget:
		err := fault.ServerError(http.StatusServiceUnavailable, "supply_budget_exhausted", "The spend cap of the "+f.quota+" serving this request is exhausted.")
		err.RetryAfter = f.retryAfter
		return err
	case ClassUpstreamServer:
		if f.Status == fault.StatusOverloaded {
			err := fault.ServerError(fault.StatusOverloaded, "upstream_overloaded", "The upstream provider is temporarily overloaded.")
			err.RetryAfter = f.retryAfter
			return err
		}
		err := fault.ServerError(http.StatusBadGateway, "upstream_unavailable", "The upstream provider failed with HTTP "+strconv.Itoa(f.Status)+".")
		if f.Status == http.StatusServiceUnavailable {
			err.RetryAfter = f.retryAfter
		}
		return err
	case ClassCredential:
		code := "upstream_authentication_failed"
		if f.Status == http.StatusForbidden {
			code = "upstream_permission_denied"
		}
		return fault.ServerError(http.StatusBadGateway, code, "The upstream provider rejected the configured credential.")
	case ClassProtocol:
		return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The upstream provider returned a malformed response.")
	case classContentFilter:
		message := "The upstream provider's content filter refused the request."
		if f.upstream != nil && f.upstream.Message != "" {
			message = f.upstream.Message
		}
		status := f.Status
		if !forwardable(status) {
			status = http.StatusBadRequest
		}
		return &fault.Error{Status: status, Type: "invalid_request_error", Code: "content_filter", Message: message}
	case ClassUpstreamClient, classContextWindow:
		message := "The upstream provider rejected the request."
		if f.upstream != nil && f.upstream.Message != "" {
			message = f.upstream.Message
		}
		if forwardable(f.Status) {
			return &fault.Error{Status: f.Status, Type: "invalid_request_error", Code: "upstream_rejected", Message: message}
		}
		return fault.ServerError(http.StatusBadGateway, "upstream_rejected", message)
	}
	return fault.ServerError(http.StatusBadGateway, "upstream_unavailable", "The upstream provider failed.")
}

func (f *AttemptFailure) FaultForSurface(surface string) *fault.Error {
	result := f.Fault()
	if surface == "bedrock" {
		f.preserveBedrockUpstream(result)
	}
	return result
}

func (f *AttemptFailure) preserveBedrockUpstream(out *fault.Error) {
	if f == nil || out == nil || out.Status <= 0 || f.upstream == nil {
		return
	}
	if f.faultErr != nil || f.contractCode != "" || f.policyCode != "" || f.aggregateTooLarge || f.quota != "" {
		return
	}
	if f.class == ClassCredential || f.Status == fault.StatusOverloaded || !fault.IsCanonicalBedrockException(f.upstream.Code) {
		return
	}
	out.Code = f.upstream.Code
	if f.upstream.Message != "" {
		out.Message = f.upstream.Message
	}
}

func (f *AttemptFailure) exceededLimit() string {
	switch f.dimension {
	case limits.DimensionInputTokens:
		return "input token limit"
	case limits.DimensionOutputTokens:
		return "output token limit"
	}
	return "limit"
}

// forwardable reports whether an upstream client-error status is returned to
// the caller unchanged; every other upstream rejection is a gateway failure.
func forwardable(status int) bool {
	switch status {
	case 400, 402, 404, 405, 408, 409, 413, 415, 422, 424:
		return true
	}
	return false
}

// A call owns mutexes, pinned authority, and request-wide accounting, so model steps update it in place.
func (s *Inference) executeModelStep(ctx context.Context, x *Run, source *wire.Request, current keyauthority.Authority) *Outcome {
	if x.Accounting.firstStep == nil {
		x.model.generation.parsed = source
		out := s.execute(ctx, x)
		x.Accounting.firstStep = &modelStepAccounting{factEnd: len(x.Accounting.facts), estimate: x.Input.estimate}
		return out
	}
	// A wildcard route serves multiple concrete models. Each tool turn must
	// retain the caller's original model, including its suffix.
	if source.Route != x.model.generation.parsed.Route || source.Family != x.model.generation.parsed.Family || !x.Accounting.cache.Bypassed() {
		return &Outcome{Err: fault.InvalidRequest("invalid_request", "The model step must use the original route and format without response caching.", nil)}
	}
	stepCtx, cancel := x.RouteContext(ctx)
	defer cancel()
	first := x.Accounting.firstStep
	actual := x.Accounting.settledTokensFor(x.Accounting.facts[:first.factEnd], first.estimate)
	if err := x.Accounting.lease.Reconcile(stepCtx, *actual); err != nil {
		if e := s.Admission.Outage(x.Caller.authority.ID, false, err); e != nil {
			return &Outcome{Err: e}
		}
	}
	x.model.generation.parsed = source
	x.Plan.Leg = RouteLeg{affinity: x.Plan.Budget.seed}
	x.Plan.Budget.allowance = 0
	x.Plan.Budget.walk = routing.RouteWalk{}
	x.Plan.Budget.classified = nil
	if e := s.plan.prepareInference(stepCtx, x, x.Plan.authorize); e != nil {
		return &Outcome{Err: e}
	}
	x.Input.estimate = requestEstimate(x)
	lease, e := s.reserveWorkflowTokens(stepCtx, x, current)
	if e != nil {
		return &Outcome{Err: e}
	}
	if e := s.plan.ReserveFallbackCost(stepCtx, x); e != nil {
		quota.SettleKey(ctx, lease, false, nil, s.Log)
		return &Outcome{Err: e}
	}
	start := len(x.Accounting.facts)
	x.Accounting.stepDispatched = false
	out := s.execute(stepCtx, x)
	quota.SettleKey(ctx, lease, x.Accounting.stepDispatched, x.Accounting.settledTokensFor(x.Accounting.facts[start:], x.Input.estimate), s.Log)
	return out
}

// execute adapts canonical inference to shared attempt execution. The
// canonical transport retains its first-byte and streaming idle deadlines.
func (s *Inference) execute(ctx context.Context, x *Run) *Outcome {
	if x.Accounting.cache.Hit() {
		return s.replayCache(ctx, x)
	}
	ctx, cancel := x.RouteContext(ctx)
	defer cancel()
	out := RunAttempts(ctx, s.executor, x, AttemptAdapter[*wire.Completion]{
		Demand: x.attemptDemand,
		Dispatch: func(ctx context.Context, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, *wire.Completion, *AttemptFailure) {
			return s.executor.attempt(ctx, x, attempt, provider, slot, fact)
		},
	})
	return &Outcome{
		Completion: out.Result,
		Err:        out.Err,
		Committed:  out.Committed,
		Cancelled:  out.Cancelled,
	}
}

// slots returns the credential slots usable for this attempt, ordered by
// priority then by deterministic weighted rendezvous on the request's
// affinity so sibling keys spread across a pool.
func (s *Executor) slots(x *Run, attempt routing.Attempt, provider *routing.Provider) []routing.Slot {
	if x.Bindings.pinnedSlot != nil {

		if !s.plan.slotAvailable(x, attempt, provider, x.Bindings.pinnedSlot) {
			return nil
		}
		return []routing.Slot{*x.Bindings.pinnedSlot}
	}
	var ordered []routing.Slot
	if attempt.Slots != nil {
		ordered = routing.ArrangeSlots(provider.Slots, attempt.Slots)
	} else {
		ordered = routing.SelectSlots(*provider, attempt.UpstreamModel, *x.Plan.Leg.Route, x.Caller.keyID, x.OperationName(), x.Identity.surfaceName(), x.Input.mode, x.Plan.Leg.affinity)
	}
	out := make([]routing.Slot, 0, len(ordered))
	for _, slot := range ordered {
		if !s.plan.slotAvailable(x, attempt, provider, &slot) || s.health.SkipLocal(provider.ID, &slot) {
			continue
		}
		out = append(out, slot)
	}

	return out
}

func (s *Planner) slotAvailable(x *Run, attempt routing.Attempt, provider *routing.Provider, slot *routing.Slot) bool {
	if !slot.Allows(attempt.UpstreamModel, x.Plan.Leg.Route.Slug, x.Caller.keyID) {
		return false
	}
	if !connectors.SecretRequired(provider.AuthMode) {
		return true
	}
	return slot.CredentialID != nil && s.Runtime.Eligibility(*slot.CredentialID) == routing.Eligible
}
