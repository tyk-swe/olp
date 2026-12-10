package notifications

import (
	"encoding/json"
	"slices"
)

type RuleEventSpec struct {
	Subject         SubjectShape
	ProjectScoped   bool
	ProjectRequired bool
	configuration   ruleConfiguration
}

type ruleConfiguration interface {
	normalize(raw json.RawMessage) (json.RawMessage, error)
}

type evaluable interface {
	ruleConfiguration
	evaluator(raw json.RawMessage) (evaluator, error)
}

type configResolver[C any] struct {
	resolve func(json.RawMessage) (C, error)
}

type evaluatedResolver[C any] struct {
	configResolver[C]
	evaluate func(C) evaluator
}

func stored[C any](resolve func(json.RawMessage) (C, error)) ruleConfiguration {
	return configResolver[C]{resolve}
}

func evaluated[C any](resolve func(json.RawMessage) (C, error), evaluate func(C) evaluator) evaluable {
	return evaluatedResolver[C]{configResolver[C]{resolve}, evaluate}
}

func (s configResolver[C]) normalize(raw json.RawMessage) (json.RawMessage, error) {
	config, err := s.resolve(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(config)
}

func (e evaluatedResolver[C]) evaluator(raw json.RawMessage) (evaluator, error) {
	config, err := e.resolve(raw)
	if err != nil {
		return nil, err
	}
	return e.evaluate(config), nil
}

func cooldownSignals(source signalSource) evaluable {
	return evaluated(resolveCooldown, func(c cooldownConfig) evaluator { return signals(source, c.CooldownSeconds) })
}

var events = map[Event]RuleEventSpec{
	EventBudgetThreshold:     {Subject: BudgetSubject, configuration: stored(resolveNothing)},
	EventProviderGrantLapsed: {configuration: stored(resolveNothing)},
	EventKeyExpiring:         {Subject: KeySubject, configuration: stored(resolveLeadTime)},
	EventReportSpend: {
		ProjectScoped: true,
		configuration: evaluated(resolveSpendReport, func(c spendReportConfig) evaluator { return c.claim }),
	},
	EventSpendSpike: {
		ProjectScoped: true, ProjectRequired: true,
		configuration: evaluated(resolveSpendSpike, func(c spendSpikeConfig) evaluator { return c.claim }),
	},
	EventBudgetExhausted: {
		ProjectScoped: true,
		configuration: cooldownSignals(signalSource{read: budgetExhaustedSignals, recoversMissing: true, announce: triggersAndRecoveries{}}),
	},
	EventProviderErrorRate: {
		configuration: evaluated(errorRateDefaults.resolve, func(c measuredConfig) evaluator {
			return signals(signalSource{read: providerErrorSignals(c), recoversMissing: true, announce: triggersAndRecoveries{}}, c.CooldownSeconds)
		}),
	},
	EventProviderCredentialFailing: {
		configuration: evaluated(credentialDefaults.resolve, func(c measuredConfig) evaluator {
			return signals(signalSource{read: credentialFailureSignals(c), announce: triggersAndRecoveries{}}, c.CooldownSeconds)
		}),
	},
	EventRouteLatency: {
		ProjectScoped: true,
		configuration: evaluated(resolveLatency, func(c latencyConfig) evaluator {
			return signals(signalSource{read: routeLatencySignals(c), recoversMissing: true, announce: triggersAndRecoveries{}}, c.CooldownSeconds)
		}),
	},
	EventModelRetirement: {
		ProjectScoped: true,
		configuration: evaluated(resolveRetirement, func(c retirementConfig) evaluator {
			return signals(signalSource{read: retirementSignals(c), recoversMissing: true, announce: triggersAndRecoveries{}}, c.CooldownSeconds)
		}),
	},
	EventProviderCircuitOpen: {
		configuration: cooldownSignals(signalSource{read: circuitSignals, recoversMissing: true, announce: recoveriesAs{recovery: EventProviderCircuitClosed}}),
	},
	EventProviderCircuitClosed: {
		configuration: cooldownSignals(signalSource{read: circuitSignals, recoversMissing: true, announce: recoveriesOnly{}}),
	},
	EventRuntimeInstallFailed: {
		configuration: cooldownSignals(signalSource{read: runtimeInstallSignals, announce: triggersAndRecoveries{}}),
	},
	EventWorkerStale: {
		configuration: cooldownSignals(signalSource{read: workerStaleSignals, announce: triggersAndRecoveries{}}),
	},
}

var evaluatedEvents = slices.Sorted(func(yield func(string) bool) {
	for event, spec := range events {
		if _, ok := spec.configuration.(evaluable); ok && !yield(string(event)) {
			return
		}
	}
})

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
	return s.configuration.normalize(raw)
}

func EvaluatedEvents() []string {
	return slices.Clone(evaluatedEvents)
}
