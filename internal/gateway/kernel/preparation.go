package kernel

import (
	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/prompts"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"net/http"
	"slices"
)

type requestPreparation struct {
	snapshot           *routing.View
	caller             *Principal
	model              *modelInput
	bindings           *Bindings
	semantics          semantics
	operationID        string
	project            string
	tools              bool
	counted            func(estimate.Family)
	inspection         guardeval.Inspection
	source             oif.Document
	route              *routing.Route
	targets            map[preparationKey]targetPreparation
	sourcePrompt       *estimate.Prompt
	requiresParameters bool
}

type preparationKey struct{ target, provider, revision, model string }

func providerPreparationKey(provider *routing.Provider, targetID, model string) preparationKey {
	return preparationKey{target: targetID, provider: provider.ID, revision: provider.RevisionID, model: model}
}

func attemptPreparationKey(attempt routing.Attempt) preparationKey {
	return preparationKey{target: attempt.TargetID, provider: attempt.ProviderID, revision: attempt.ProviderRevisionID, model: attempt.UpstreamModel}
}

type targetPreparation struct {
	connection         *routing.Provider
	guardrailDecisions []guardrail.Evidence
	provider           preparedProvider
	unary              unaryAdmission
}

type unaryAdmission struct {
	plan               *unary.Plan
	estimate           int64
	parameters         routing.Names
	receipt            oif.Receipt
	guardrailDecisions []guardrail.Evidence
}

type preparationEvidence struct {
	receipt    *oif.Receipt
	guardrails []guardrail.Evidence
	planClass  string
	document   oif.Document
}

func (x *modelInput) requestDocument() oif.Document {
	if x.unary != nil {
		return x.unary.source.Document()
	}
	if x.generation.parsed != nil {
		return x.generation.parsed.OIF().Document()
	}
	return oif.Document{}
}

func (x *Run) preparation() *requestPreparation {
	source := x.model.requestDocument()
	if x.Plan.Leg.prepared == nil || x.Plan.Leg.prepared.source != source || x.Plan.Leg.prepared.route != x.Plan.Leg.Route {
		snapshot := x.Snapshot()
		route := x.Plan.named()
		x.Plan.Leg.prepared = &requestPreparation{
			source: source, route: x.Plan.Leg.Route, snapshot: snapshot,
			requiresParameters: x.Plan.requiresParameters(snapshot, x.Caller.keyID),
			caller:             &x.Caller, model: &x.model, bindings: &x.Bindings, semantics: x.Input.semantics,
			operationID: x.OperationName(), project: x.captureProject(), tools: route != nil && route.ToolExecution == "gateway",
			counted: x.Identity.counted, inspection: x.inspection(),
		}
	}
	return x.Plan.Leg.prepared
}

func (p *requestPreparation) provider(connection *routing.Provider, key preparationKey, payload bool, build func() (preparedProvider, error)) (preparedProvider, error) {
	record := p.targets[key]
	if record.provider.invocation.Prepared.Document().Valid() || !payload && record.provider.demand != nil {
		return record.provider, nil
	}
	prepared, err := build()
	evidence := guardrail.MergeEvidence(record.guardrailDecisions, prepared.guardrailDecisions)
	if err != nil {
		p.remember(key, record.withEvidence(evidence))
		return prepared, err
	}
	p.remember(key, targetPreparation{connection: connection,
		guardrailDecisions: evidence, provider: prepared, unary: record.unary,
	})
	return prepared, nil
}

func (p *requestPreparation) operation(connection *routing.Provider, key preparationKey, payload bool, build func() (unaryAdmission, error)) (unaryAdmission, error) {
	record := p.targets[key]
	if record.unary.plan != nil || !payload && record.unary.receipt.Operation != "" {
		return record.unary, nil
	}
	prepared, err := build()
	evidence := guardrail.MergeEvidence(record.guardrailDecisions, prepared.guardrailDecisions)
	if err != nil {
		p.remember(key, record.withEvidence(evidence))
		return prepared, err
	}
	p.remember(key, targetPreparation{connection: connection,
		guardrailDecisions: evidence, unary: prepared, provider: record.provider,
	})
	return prepared, nil
}

func (x *Run) attemptProvider(a routing.Attempt) (routing.Provider, bool) {
	if p := x.Plan.Leg.prepared; p != nil && p.route == x.Plan.Leg.Route {
		if current := p.targets[attemptPreparationKey(a)].connection; current != nil {
			return *current, true
		}
	}
	return x.Snapshot().FindProvider(a.ProviderID)
}

func (p *requestPreparation) hasAttempt(attempt routing.Attempt) bool {
	if p == nil {
		return false
	}
	record, ok := p.targets[attemptPreparationKey(attempt)]
	return ok && (record.provider.invocation.Prepared.Document().Valid() || record.provider.demand != nil || record.unary.plan != nil)
}

func (p *requestPreparation) attemptEvidence(attempt routing.Attempt) preparationEvidence {
	return p.evidence(attemptPreparationKey(attempt))
}

func (p *requestPreparation) factEvidence(fact *events.AttemptFact) preparationEvidence {
	return p.evidence(preparationKey{target: fact.TargetID, provider: fact.ProviderID, revision: fact.ProviderRevisionID, model: fact.UpstreamModel})
}

func (p *requestPreparation) evidence(key preparationKey) preparationEvidence {
	record := p.targets[key]
	planClass := record.unary.receipt.Class
	if receipt := record.provider.receipt; receipt != nil && record.unary.receipt.Operation == "" {
		planClass = receipt.Class
	}
	return preparationEvidence{
		receipt: record.provider.receipt, guardrails: slices.Clone(record.guardrailDecisions), planClass: planClass,
		document: record.provider.invocation.Prepared.Document(),
	}
}

func (r targetPreparation) withEvidence(evidence []guardrail.Evidence) targetPreparation {
	return targetPreparation{connection: r.connection,
		guardrailDecisions: evidence, provider: r.provider, unary: r.unary,
	}
}

func (r targetPreparation) heavy() bool {
	return r.provider.plan != nil || r.provider.invocation.Prepared.Document().Valid() || r.unary.plan != nil
}

func (r targetPreparation) discard(planning bool) targetPreparation {
	return targetPreparation{connection: r.connection,
		guardrailDecisions: r.guardrailDecisions,
		provider: preparedProvider{
			admitted: r.provider.admitted, parameters: retainedParameters(r.provider.parameters, planning),
			demand: r.provider.demand, receipt: r.provider.receipt,
			guardrailSegments: r.provider.guardrailSegments, guardrailDecisions: r.provider.guardrailDecisions,
		},
		unary: unaryAdmission{
			estimate: r.unary.estimate, parameters: retainedParameters(r.unary.parameters, planning),
			receipt: r.unary.receipt, guardrailDecisions: r.unary.guardrailDecisions,
		},
	}
}

func retainedParameters(parameters routing.Names, planning bool) routing.Names {
	if !planning || parameters == nil {
		return nil
	}
	return routing.Listed(parameters())
}

func (p *requestPreparation) remember(key preparationKey, record targetPreparation) {
	if p.targets == nil {
		p.targets = make(map[preparationKey]targetPreparation)
	}
	p.targets[key] = p.retained(key, record)
}

func (p *requestPreparation) retained(key preparationKey, record targetPreparation) targetPreparation {
	count := 0
	for otherKey, other := range p.targets {
		if otherKey != key && other.heavy() {
			count++
		}
	}
	if count >= keptEncodings {
		return record.discard(p.requiresParameters)
	}
	return record
}

func (p *requestPreparation) finishPlanning(attempts []routing.Attempt) {
	keep := make(map[preparationKey]bool, keptEncodings)
	for _, attempt := range attempts {
		if len(keep) >= keptEncodings {
			break
		}
		keep[attemptPreparationKey(attempt)] = true
	}
	for key, record := range p.targets {
		if !keep[key] {
			p.targets[key] = record.discard(false)
		}
	}
}

func (p *requestPreparation) activate(attempt routing.Attempt) {
	key := attemptPreparationKey(attempt)
	for other, record := range p.targets {
		if other != key {
			p.targets[other] = record.discard(false)
		}
	}
}

// requiresParameters is fixed by the policies of this route leg. Only those
// policies need parameter metadata after an evicted plan has been released.
func (x *RoutePlan) requiresParameters(snapshot *routing.View, key string) bool {
	requested := func(p *bool) bool { return p != nil && *p }
	if x.preferences != nil && requested(x.preferences.RequireParameters) {
		return true
	}
	requires := func(p *routing.Policy) bool {
		return p != nil && (requested(p.Constraints.RequireParameters) || requested(p.Defaults.RequireParameters))
	}
	if x.Leg.Route != nil && requires(x.Leg.Route.Policy) {
		return true
	}
	return snapshot.RequiresParameters(key)
}

type ParsedRequest struct {
	Request   *wire.Request
	Reference *usage.PromptReference
	Decoded   int64
}

func (s *Inference) parsePrompt(x *Run, family wire.Format, body []byte, pathModel string, authorize func(*routing.Route) *fault.Error, affinityKey string) (ParsedRequest, *fault.Error) {
	doc, err := protocols.ParseSource(family, body)
	if err != nil {
		return ParsedRequest{}, fault.Request(err)
	}
	return s.parsePromptDocument(x.Identity.release, x.Input.body, family, doc, pathModel, authorize, nil, affinityKey, x.Identity.id)
}

func (s *Inference) parsePromptDocument(rel *release.Release, body *ingress.MeasuredBody, family wire.Format, doc oif.Document, pathModel string, authorize func(*routing.Route) *fault.Error, bindings []oif.Change, affinityKey, requestID string) (ParsedRequest, *fault.Error) {
	expanded, prompt, promptErr := prompts.Expand(prompts.Scope{
		Snapshot: rel.Snapshot(), MaxBodyBytes: s.Config.MaxBodyBytes,
		AffinityKey: affinityKey,
		RequestID:   requestID,
		Admit: func(route *routing.Route) *fault.Error {
			if e := authorize(route); e != nil {
				return e
			}
			return checkBody(rel, body, route)
		},
	}, family, doc, pathModel)
	if promptErr != nil {
		return ParsedRequest{}, promptErr
	}
	bound, err := oif.Apply(expanded, bindings)
	if err != nil {
		return ParsedRequest{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The prompt could not be prepared.")
	}
	parsed, err := protocols.ParseDocument(family, bound, pathModel)
	if err != nil {
		return ParsedRequest{}, fault.Request(err)
	}
	return ParsedRequest{Request: parsed, Reference: prompt, Decoded: int64(max(expanded.Len(), bound.Len()))}, nil
}
