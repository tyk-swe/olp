package notifications

import (
	"encoding/json"
	"slices"
)

type RuleEventSpec struct {
	Subject         SubjectShape
	ProjectScoped   bool
	ProjectRequired bool
	normalize       func(json.RawMessage) (json.RawMessage, error)
	evaluator       func(json.RawMessage) (evaluator, error)
}

func normalizeConfig[C any](resolve func(json.RawMessage) (C, error)) func(json.RawMessage) (json.RawMessage, error) {
	return func(raw json.RawMessage) (json.RawMessage, error) {
		config, err := resolve(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(config)
	}
}

func evaluatedSpec[C any](projectScoped, projectRequired bool, resolve func(json.RawMessage) (C, error), evaluate func(C) evaluator) RuleEventSpec {
	return RuleEventSpec{
		ProjectScoped:   projectScoped,
		ProjectRequired: projectRequired,
		normalize:       normalizeConfig(resolve),
		evaluator: func(raw json.RawMessage) (evaluator, error) {
			config, err := resolve(raw)
			if err != nil {
				return nil, err
			}
			return evaluate(config), nil
		},
	}
}

func cooldownSpec(projectScoped bool, source signalSource) RuleEventSpec {
	return evaluatedSpec(projectScoped, false, resolveCooldown, func(c cooldownConfig) evaluator {
		return signals(source, c.CooldownSeconds)
	})
}

var events = map[Event]RuleEventSpec{
	EventBudgetThreshold:     {Subject: BudgetSubject, normalize: normalizeConfig(resolveNothing)},
	EventProviderGrantLapsed: {normalize: normalizeConfig(resolveNothing)},
	EventKeyExpiring:         {Subject: KeySubject, normalize: normalizeConfig(resolveLeadTime)},
	EventKeyRotated:          {ProjectScoped: true, normalize: normalizeConfig(resolveNothing)},
	EventReportSpend: evaluatedSpec(true, false, resolveSpendReport, func(c spendReportConfig) evaluator {
		return c.claim
	}),
	EventSpendSpike: evaluatedSpec(true, true, resolveSpendSpike, func(c spendSpikeConfig) evaluator {
		return c.claim
	}),
	EventBudgetExhausted: cooldownSpec(true, signalSource{read: budgetExhaustedSignals, recoversMissing: true}),
	EventProviderErrorRate: evaluatedSpec(false, false, errorRateDefaults.resolve, func(c measuredConfig) evaluator {
		return signals(signalSource{read: providerErrorSignals(c), recoversMissing: true}, c.CooldownSeconds)
	}),
	EventProviderCredentialFailing: evaluatedSpec(false, false, credentialDefaults.resolve, func(c measuredConfig) evaluator {
		return signals(signalSource{read: credentialFailureSignals(c)}, c.CooldownSeconds)
	}),
	EventRouteLatency: evaluatedSpec(true, false, resolveLatency, func(c latencyConfig) evaluator {
		return signals(signalSource{read: routeLatencySignals(c), recoversMissing: true}, c.CooldownSeconds)
	}),
	EventModelRetirement: evaluatedSpec(true, false, resolveRetirement, func(c retirementConfig) evaluator {
		return signals(signalSource{read: retirementSignals(c), recoversMissing: true}, c.CooldownSeconds)
	}),
	EventProviderCircuitOpen:   cooldownSpec(false, signalSource{read: circuitSignals, recoversMissing: true, announce: announcePolicy{recoveryEvent: EventProviderCircuitClosed}}),
	EventProviderCircuitClosed: cooldownSpec(false, signalSource{read: circuitSignals, recoversMissing: true, announce: announcePolicy{recoveryOnly: true}}),
	EventRuntimeInstallFailed:  cooldownSpec(false, signalSource{read: runtimeInstallSignals}),
	EventWorkerStale:           cooldownSpec(false, signalSource{read: workerStaleSignals}),
}

var evaluatedEvents = func() []string {
	names := make([]string, 0, len(events))
	for event, spec := range events {
		if spec.evaluator != nil {
			names = append(names, string(event))
		}
	}
	slices.Sort(names)
	return names
}()

// cappedEvents are the events whose rules share EvaluatedRuleLimit: the
// evaluated ones, and key.rotated, which writes once per matching rule while
// rotation holds the authority lock.
var cappedEvents = append(slices.Clone(evaluatedEvents), string(EventKeyRotated))

type SubjectShape int

const (
	NoSubject SubjectShape = iota
	BudgetSubject
	KeySubject
)

func LookupRuleEvent(event Event) (RuleEventSpec, bool) {
	spec, ok := events[event]
	return spec, ok
}

func (s RuleEventSpec) Normalize(raw json.RawMessage) (json.RawMessage, error) {
	return s.normalize(raw)
}

func CappedEvents() []string {
	return slices.Clone(cappedEvents)
}
