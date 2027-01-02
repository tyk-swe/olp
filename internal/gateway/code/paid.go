package code

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/sessions"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/connectors"
	providerconfig "github.com/tyk-swe/olp/internal/connectors/config"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"go.opentelemetry.io/otel/trace"
)

type paidAttempt struct {
	forwarder            *Forwarder
	runner               *paidRunner
	end                  attemptResult
	attemptID            string
	lease                *admission.Lease
	observer             codewire.Observer
	model, publicModel   string
	credentialGeneration int64
	sensitive            egress.Sensitive
	provider             routing.Provider
	slot                 routing.Slot
	connector            connectors.Config
	family               wire.Format
	route                code.Route
	release              *release.Release
	authority            authority.Authority
	targetLease          *quota.TargetReservation
	demand               quota.TokenDemand
	supplyLeases         []*admission.Lease
	price                *rates.RoutingPrice
	discount             *rates.RoutingDiscount
	card                 *rates.RoutingCardRevision
	started              time.Time
	usage                *wire.Usage
	usageComplete        bool
	stream               bool
}

func codeFamily(protocol code.Protocol) wire.Format {
	switch protocol {
	case code.ProtocolResponses:
		return wire.Responses
	case code.ProtocolMessages:
		return wire.Anthropic
	default:
		return wire.Chat
	}
}

type paidCodePricing struct {
	provider routing.Provider
	slot     routing.Slot
	family   wire.Format
	stream   bool
	demand   estimate.Estimate
	now      time.Time
	price    *rates.RoutingPrice
	discount *rates.RoutingDiscount
	card     *rates.RoutingCardRevision
	cost     rates.Cost
	charge   rates.Cost
}

func (f *Forwarder) resolvePaidCodeTarget(req codeRequest, operation code.Operation, verified authority.Authority, fallback bool) (paidCodePricing, error) {
	if !req.route.PaidParticipation {
		return paidCodePricing{}, code.Refuse(403, "code_paid_participation_disabled")
	}
	if req.transport != adapter.HTTP || operation.Name == "compact" || operation.Name == "prewarm" {
		return paidCodePricing{}, code.Refuse(400, "code_paid_operation_unsupported")
	}
	target := req.route.PaidTarget(operation.Model, fallback)
	provider, exists := req.release.Snapshot().FindCodePaidConnection(req.route.RevisionID + ":" + target.ProviderID)
	slotIndex := slices.IndexFunc(provider.Slots, func(slot routing.Slot) bool { return slot.ID == target.SlotID })
	if !exists || !provider.Enabled || provider.ProjectID == nil || *provider.ProjectID != req.route.ProjectID || slotIndex < 0 {
		return paidCodePricing{}, code.Refuse(503, "code_paid_target_unavailable")
	}
	slot := provider.Slots[slotIndex]
	if !slot.Enabled || slot.CredentialID == nil || slot.CredentialVersion == nil || !slot.Allows(operation.Model, req.route.Slug, verified.ID) || f.runtime.Eligibility(*slot.CredentialID) != routing.Eligible {
		return paidCodePricing{}, code.Refuse(403, "code_paid_target_denied")
	}
	family := codeFamily(req.inbound.protocol)
	native, nativeOK := routing.CodePaidProtocol(provider, operation.Model)
	if !nativeOK || native != req.inbound.protocol {
		return paidCodePricing{}, code.Refuse(400, "code_paid_operation_unsupported")
	}
	parsed, parseErr := protocols.ParseForModel(family, req.body, operation.PublicModel())
	if parseErr != nil {
		return paidCodePricing{}, code.Refuse(400, "code_body_invalid")
	}
	mode := "unary"
	if parsed.Stream {
		mode = "streaming"
	}
	if !provider.Supports(operation.Model, "generation", family.Surface(), mode) {
		return paidCodePricing{}, code.Refuse(400, "code_paid_operation_unsupported")
	}
	demand := estimate.Walk(parsed).Estimate(catalog.TokenCounter(operation.Model), nil)
	now := f.now()
	inputs := f.runtime.RoutingInputs()
	price := inputs.Price(string(provider.Kind), provider.ID, provider.VendorID, operation.Model, "generation", now)
	if price == nil {
		return paidCodePricing{}, code.Refuse(503, "code_paid_pricing_unavailable")
	}
	discount := inputs.Discount(string(provider.Kind), provider.ID, provider.VendorID, now)
	cost, priced := price.CostBound(demand.InputExposure(), demand.Reply(), true, now, discount)
	if !priced {
		return paidCodePricing{}, code.Refuse(503, "code_paid_pricing_unavailable")
	}
	card, cardKnown := inputs.RateCardRevision(&req.route.ProjectID, now)
	if !cardKnown {
		return paidCodePricing{}, code.Refuse(503, "code_paid_pricing_unavailable")
	}
	charge, chargePriced := cost, true
	if card != nil {
		charge, chargePriced = card.ChargeBound(demand.InputExposure(), demand.Reply(), true, now, cost, string(provider.Kind), provider.VendorID, operation.Model, "generation")
	}
	if !chargePriced {
		return paidCodePricing{}, code.Refuse(503, "code_paid_pricing_unavailable")
	}
	return paidCodePricing{provider: provider, slot: slot, family: family, stream: parsed.Stream, demand: demand, now: now, price: price, discount: discount, card: card, cost: cost, charge: charge}, nil
}

func (f *Forwarder) preparePaidCode(req codeRequest, operation code.Operation, verified authority.Authority, recovery *sessions.Recovery, fallback bool) (*paidAttempt, error) {
	priced, err := f.resolvePaidCodeTarget(req, operation, verified, fallback)
	if err != nil {
		return nil, err
	}
	labels, labelErr := ingress.ParseAttribution(req.r, verified)
	if labelErr != nil {
		return nil, code.Refuse(labelErr.Status, "code_"+labelErr.Code)
	}
	permit, err := f.ledger.AdmitPaid(req.r.Context(), sessions.PaidAdmission{Admission: sessions.Admission{Route: req.route, APIKeyID: verified.ID, EndUserDigest: verified.EndUserDigest, Attribution: labels, Operation: operation, PreviousResponse: req.observation.PreviousResponse, InitialRecovery: req.observation.Recoverable, Recovery: recovery, ModelSource: req.release.Snapshot(), ModelPath: req.inbound.path, ModelTransport: req.transport}, Fallback: fallback, Authority: verified, Provider: priced.provider, Slot: priced.slot})
	if err != nil {
		return nil, err
	}
	a := &paidAttempt{
		forwarder: f, runner: newPaidRunner(req.route.PaidTarget(operation.Model, fallback), permit),
		attemptID: permit.Attempt.ID, model: operation.Model, publicModel: operation.PublicModel(),
		observer: codeObserver(adapter.Endpoint{Protocol: req.inbound.protocol}, req.observation.ChatChoices),
		provider: priced.provider, slot: priced.slot, connector: priced.provider.Connector(), family: priced.family,
		route: req.route, release: req.release, authority: permit.Authority, price: priced.price,
		discount: priced.discount, card: priced.card, started: priced.now, stream: priced.stream,
	}
	ready := false
	defer func() {
		if !ready {
			a.finish(req.r.Context())
		}
	}()
	if err := a.reserve(req.r, verified, labels, priced); err != nil {
		return nil, err
	}
	ready = true
	return a, nil
}

func (a *paidAttempt) reserve(r *http.Request, verified authority.Authority, labels map[string]string, priced paidCodePricing) error {
	f := a.forwarder
	current, err := requestpolicy.BindWorkload(a.authority, verified)
	if err != nil {
		return err
	}
	a.authority = current
	if failure := f.gate.CheckKeyAddress(r, current); failure != nil {
		return code.Refuse(failure.Status, "code_ip_not_allowed")
	}
	fresh, failure := f.gate.IdentifyEndUser(r, current)
	if failure != nil || fresh.EndUserDigest != verified.EndUserDigest {
		return code.Refuse(403, "code_end_user_invalid")
	}
	a.authority = fresh.WithRequestContext(labels, fresh.EndUserDigest)
	hold := quota.CostReservation{Amount: priced.cost.String(), Charge: priced.charge.String(), RequestID: a.attemptID}
	lease, failure := f.admission.ReserveKey(r.Context(), a.authority.LimitsFor(a.route.Slug), quota.KeyRequest{
		Surface: "code", Tokens: priced.demand.Tokens(), TTL: codeGenerationTimeout + time.Minute, Cost: hold,
	})
	if failure != nil {
		return code.Refuse(failure.Status, "code_"+failure.Code)
	}
	a.lease = lease
	a.demand = quota.DemandOf(priced.demand)
	targetLease, rejection, skip := f.admission.ReserveTarget(r.Context(), &priced.provider, &priced.slot, a.demand, codeGenerationTimeout+time.Minute, "code", "", 0)
	if rejection != nil {
		return code.Refuse(429, "code_paid_target_rate_limited")
	}
	if skip {
		return code.Refuse(503, "code_limits_unavailable")
	}
	a.targetLease = targetLease
	supply, err := f.reservePaidSupply(r.Context(), priced.provider, priced.slot, hold)
	a.supplyLeases = supply
	return err
}

func (f *Forwarder) reservePaidSupply(ctx context.Context, provider routing.Provider, slot routing.Slot, hold quota.CostReservation) ([]*admission.Lease, error) {
	caps := quota.AttemptCaps(&routing.Route{}, &provider, &slot)
	if len(caps) <= 1 {
		return nil, nil
	}
	return f.reservePaidCaps(ctx, caps[1:], hold)
}

func (f *Forwarder) reservePaidCaps(ctx context.Context, owners []quota.CappedOwner, hold quota.CostReservation) ([]*admission.Lease, error) {
	active := make([]quota.CappedOwner, 0, len(owners))
	for _, owner := range owners {
		if owner.Limits != nil {
			active = append(active, owner)
		}
	}
	if len(active) == 0 {
		return nil, nil
	}
	if failure := f.admission.CheckCostAccounting(ctx); failure != nil {
		return nil, code.Refuse(failure.Status, "code_"+failure.Code)
	}
	ownerIDs := make([]string, len(active))
	for i, owner := range active {
		ownerIDs[i] = owner.ID
	}
	if failure := f.admission.CheckPendingCostOwners(ctx, ownerIDs); failure != nil {
		return nil, code.Refuse(failure.Status, "code_"+failure.Code)
	}
	if !f.admission.Ready() {
		return nil, code.Refuse(503, "code_limits_unavailable")
	}
	requests := make([]admission.Request, len(active))
	for i, owner := range active {
		requests[i] = hold.On(quota.CapRequest(owner, codeGenerationTimeout+time.Minute))
	}
	leases, _, err := f.admission.ReserveAll(ctx, requests)
	if _, ok := errors.AsType[*limits.ExceededError](err); ok {
		return nil, code.Refuse(429, "code_budget_exhausted")
	}
	if err != nil {
		return nil, code.Refuse(503, "code_limits_unavailable")
	}
	return leases, nil
}

func (a *paidAttempt) execute(w http.ResponseWriter, req codeRequest) error {
	ctx := req.r.Context()
	body, stripped, err := a.requestBody(req)
	rewritten := stripped || a.model != a.publicModel
	if stripped {
		w.Header().Set(reasoning.Header, "dropped")
		a.forwarder.business.ReasoningDropped(a.route.Slug, "incompatible")
	}
	if err != nil {
		return err
	}
	if a.runner != nil {
		return a.executeRunner(w, req, body)
	}
	cfg := paidCodeConfiguration(a.provider)
	fp := fingerprintConfig("", cloak.ProfileNone, nil, !rewritten)
	client, pooled, err := a.forwarder.pooledClient(ctx, req.release, cfg, a.provider.ID, "paid:"+a.slot.ID, fp)
	if err != nil {
		return err
	}
	if !pooled {
		defer client.CloseIdleConnections()
	}
	if err := a.end.dispatch(ctx, a.forwarder.ledger, a.attemptID); err != nil {
		return err
	}
	request, err := a.buildRequest(req.r, body, rewritten, pooled)
	if err != nil {
		return err
	}
	upstream, err := client.Do(request)
	if err != nil {
		a.transportFailed(ctx, err)
		return code.Refuse(502, "code_upstream_unavailable")
	}
	defer func() { _ = upstream.Body.Close() }()
	a.response(ctx, upstream.StatusCode, upstream.Header)
	return a.deliverPaid(w, req, upstream)
}

func (a *paidAttempt) deliverPaid(w http.ResponseWriter, req codeRequest, upstream *http.Response) error {
	response, err := a.safePaidResponse(upstream)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	metered, finishUsage := a.meterPaidResponse(response)
	defer finishUsage()
	delivery := nativeResponse{nativeResponseObserver: a, body: metered, result: &a.end, observer: a.observer, protocol: req.inbound.protocol, model: a.model, publicModel: a.publicModel, requireTerminal: a.runner != nil}
	delivery.deliver(req.r.Context(), w, response, strings.Join(req.r.Header.Values("Accept-Encoding"), ","), nil)
	return nil
}

func (a *paidAttempt) requestBody(req codeRequest) ([]byte, bool, error) {
	source, stripped, err := withoutCarrier(req.body, codeFamily(req.inbound.protocol))
	switch {
	case err != nil:
		return nil, false, code.Refuse(400, "code_body_invalid")
	case a.model != a.publicModel:
		body, rewriteErr := codewire.RewriteRequestModel(source, a.publicModel, a.model)
		return body, stripped, rewriteErr
	case stripped || a.runner != nil:
		return source, stripped, nil
	default:
		return req.raw, false, nil
	}
}

func (a *paidAttempt) buildRequest(r *http.Request, body []byte, rewritten, pooled bool) (*http.Request, error) {
	target, err := a.requestURL(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	headers := codewire.ForwardHeaders(r.Header, true)
	if _, present := headers["User-Agent"]; !present {
		headers["User-Agent"] = []string{""}
	}
	request, err := newCodeHTTPRequest(r.Context(), target, body, headers, rewritten, rewritten, false)
	if err != nil {
		return nil, err
	}
	request.Trailer = codewire.ForwardTrailers(r.Trailer, r.Header, true)
	frameCodeHTTPRequest(request, pooled)
	if err := a.authorize(request, body); err != nil {
		return nil, err
	}
	normalizeCodeUserAgent(request.Header)
	return request, nil
}

func (a *paidAttempt) requestURL(query string) (string, error) {
	target, err := connectortransport.Endpoints().URL(a.connector, a.family, a.model, a.stream)
	if err != nil {
		return "", code.Refuse(502, "code_connection_invalid")
	}
	u, err := url.Parse(target)
	if err != nil {
		return "", code.Refuse(502, "code_connection_invalid")
	}
	if _, err := a.forwarder.egress.ValidateEndpoint(u.String()); err != nil {
		return "", code.Refuse(502, "code_egress_refused")
	}
	if query != "" {
		if u.RawQuery != "" {
			return "", code.Refuse(400, "code_query_unsupported")
		}
		u.RawQuery = query
	}
	return u.String(), nil
}

func (a *paidAttempt) authorize(request *http.Request, body []byte) error {
	secret, generation, err := a.forwarder.runtime.Secret(request.Context(), a.release, *a.slot.CredentialID)
	if err != nil {
		return code.Refuse(503, "code_paid_credential_unavailable")
	}
	if err := a.connector.ApplySemantic(request); err != nil {
		return code.Refuse(503, "code_paid_configuration_unsupported")
	}
	sensitive, err := a.forwarder.auth.Apply(request.Context(), request, a.connector, secret, body)
	if err != nil {
		return code.Refuse(503, "code_paid_credential_unavailable")
	}
	a.sensitive = sensitive
	a.credentialGeneration = generation
	return nil
}

func (a *paidAttempt) observe(ctx context.Context, observation code.Observation) {
	if observation.ResponseID != "" {
		a.forwarder.recordCodeReference(ctx, a.attemptID, observation.ResponseID)
	}
	if observation.Status != 0 {
		a.response(ctx, observation.Status, nil)
	}
	if observation.Outcome != nil {
		a.outcome(ctx, *observation.Outcome)
	}
	if a.runner != nil && observation.Terminal {
		a.runner.completed = observation.Successful
	}
	a.end.recordTerminal(observation)
}

func (a *paidAttempt) observeUnary(ctx context.Context, body []byte) {
	a.end.observeUnary(ctx, a.observer, body, a.observe)
}

func (a *paidAttempt) response(ctx context.Context, status int, _ http.Header) {
	a.end.status = status
	a.outcome(ctx, codeResponseOutcome(status))
	if a.runner == nil && status == http.StatusUnauthorized {
		a.forwarder.runtime.CredentialRefused(*a.slot.CredentialID, a.credentialGeneration)
	}
}

func (a *paidAttempt) outcome(ctx context.Context, outcome code.Outcome) {
	a.forwarder.recordCodeOutcome(ctx, a.attemptID, outcome)
}

func (a *paidAttempt) transportFailed(ctx context.Context, _ error) {
	if ctx.Err() == nil {
		a.outcome(ctx, code.Outcome{Origin: "gateway", Kind: "transport_error"})
	}
}

func (a *paidAttempt) finish(ctx context.Context) {
	if a.end.finished {
		return
	}
	a.end.finished = true
	a.forwarder.recordCodeEnd(ctx, a.attemptID, a.end)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	a.forwarder.settleCodeAttempt(ctx, a.attemptID, a.end)
	a.settlePaidUsage(ctx)
}

func (a *paidAttempt) settlePaidUsage(ctx context.Context) {
	observed := a.usage != nil && a.usageComplete && a.end.terminal && !a.end.conflicting
	success := a.end.status >= 200 && a.end.status < 300 && (a.runner == nil || a.runner.completed && !a.end.conflicting)
	measured := a.usage
	money := func() (string, string) {
		if !a.end.dispatched || measured == nil {
			return "", ""
		}
		cost, known := a.price.Cost(usage.ObservedAttemptUsage(measured, observed, "generation"), a.started, success, a.discount)
		if !known {
			return "", ""
		}
		if a.card == nil {
			return cost.String(), cost.String()
		}
		charge, chargeKnown := a.card.Charge(usage.ObservedAttemptUsage(measured, observed, "generation"), a.started, success, &cost, string(a.provider.Kind), a.provider.VendorID, a.model, "generation")
		if !chargeKnown {
			return cost.String(), ""
		}
		return cost.String(), charge.String()
	}
	cost, charge := money()
	a.lease.SetActualCost(cost, charge)
	for _, lease := range a.supplyLeases {
		lease.SetActualCost(cost, cost)
	}
	mode := "unary"
	if a.stream {
		mode = "streaming"
	}
	outcome := "failure"
	if success {
		outcome = "success"
	}
	fact := events.AttemptFact{VendorID: a.provider.VendorID, Class: outcome, TargetID: a.slot.ID, ProviderID: a.provider.ID, ProviderRevisionID: a.provider.RevisionID, UpstreamModel: a.model, SlotID: a.slot.ID, CredentialID: *a.slot.CredentialID, CredentialVersion: *a.slot.CredentialVersion, Price: a.price, PricingPinned: true, Discount: a.discount, CardPinned: true, CardRev: a.card, Budgets: []string{a.route.ID, a.provider.ID, a.slot.ID}, Ordinal: 1, Mode: mode, StartedAt: a.started, Duration: a.forwarder.clock().Sub(a.started), Status: a.end.status, Usage: measured, UsageObserved: measured != nil, UsageComplete: observed, BillingUncertain: a.end.dispatched && !observed}
	a.targetLease.Settle(ctx, a.end.dispatched, quota.SettledAttemptUsage(&fact, a.demand))
	leases := make([]*admission.Lease, 0, len(a.supplyLeases)+1)
	leases = append(leases, a.supplyLeases...)
	leases = append(leases, a.lease)
	quota.SettleKeys(ctx, a.end.dispatched, a.end.usage.Total, a.forwarder.log, leases...)
	if !a.end.dispatched {
		return
	}
	if a.forwarder.sink != nil {
		a.forwarder.sink.Terminal(events.Envelope{SpanContext: trace.SpanContextFromContext(ctx), RequestID: a.attemptID, AccountingID: a.attemptID, KeyID: a.authority.ID, AgentPrincipalID: a.authority.DelegationAgentID, MemberPrincipalID: a.authority.DelegationMemberID, DelegationPairDigest: a.authority.DelegationPairDigest, EndUserDigest: a.authority.EndUserDigest, BudgetGroupID: a.authority.BudgetGroup.ID, Attribution: a.authority.Attribution, Route: a.route.Slug, RouteRevisionID: a.route.RevisionID, RuntimeGenerationID: a.release.Snapshot().Generation().ID, ReleaseSequence: a.release.Sequence, Family: string(a.family), Operation: "generation", Surface: a.family.Surface(), Mode: fact.Mode, Outcome: outcome, Status: a.end.status, Committed: true, StartedAt: a.started, CompletedAt: a.forwarder.clock(), Duration: a.forwarder.clock().Sub(a.started), Usage: measured, Attempts: []events.AttemptFact{fact}})
	}
}

func paidCodeConfiguration(provider routing.Provider) routing.Configuration {
	config := routing.Configuration{Identity: providerconfig.Identity[string]{Kind: provider.Kind, Endpoint: provider.Endpoint}}
	config.Options.Network = provider.Network
	return config
}
