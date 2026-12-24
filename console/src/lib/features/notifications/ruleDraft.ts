import { required, validated, wholeNumber, type FieldErrors, type Validation } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import type { CreateRuleInput, RuleEvent, UpdateRuleInput } from './api';

type FieldKey =
  | 'threshold'
  | 'recovery_threshold'
  | 'window_seconds'
  | 'minimum_samples'
  | 'cooldown_seconds'
  | 'lead_days'
  | 'lead_time_seconds'
  | 'baseline_days'
  | 'minimum_history_days'
  | 'increase_percent'
  | 'minimum_increase';
export type RuleField = 'name' | 'subjectId' | 'destinationId' | FieldKey;
export const ruleRowServerFields: Readonly<Record<string, RuleField>> = {
  name: 'name',
  destination_id: 'destinationId'
};
export const ruleServerFields: Readonly<Record<string, RuleField>> = {
  ...ruleRowServerFields,
  subject_id: 'subjectId',
  threshold_percent: 'threshold'
};
type ConfigurationField = { key: FieldKey; label: string; inputmode: 'numeric' | 'decimal' };
type EventDefinition = {
  event: RuleEvent;
  label: string;
  scope: 'project' | 'installation';
  fields: readonly ConfigurationField[];
};
const cooldown: ConfigurationField = { key: 'cooldown_seconds', label: 'Cooldown seconds', inputmode: 'numeric' };
const samples: readonly ConfigurationField[] = [
  { key: 'window_seconds', label: 'Window seconds', inputmode: 'numeric' },
  { key: 'minimum_samples', label: 'Minimum samples', inputmode: 'numeric' },
  cooldown
];
function thresholdFields(threshold: string, recovery: string): readonly ConfigurationField[] {
  return [
    { key: 'threshold', label: threshold, inputmode: 'decimal' },
    { key: 'recovery_threshold', label: recovery, inputmode: 'decimal' },
    ...samples
  ];
}
type EventRow = readonly [label: string, scope: EventDefinition['scope'], fields?: readonly ConfigurationField[]];
function eventDefinitions(rows: Readonly<Record<RuleEvent, EventRow>>): Record<RuleEvent, EventDefinition> {
  return Object.fromEntries(
    Object.entries(rows).map(([event, [label, scope, fields = []]]) => [event, { event, label, scope, fields }])
  ) as Record<RuleEvent, EventDefinition>;
}
export const ruleEvents = eventDefinitions({
  'budget.threshold': ['Budget threshold', 'project'],
  'budget.exhausted': ['Budget exhausted', 'project', [cooldown]],
  'provider.grant.lapsed': ['Grant lapsed', 'installation'],
  'provider.circuit.open': ['Provider circuit opened', 'installation', [cooldown]],
  'provider.circuit.closed': ['Provider circuit closed', 'installation', [cooldown]],
  'provider.error_rate': [
    'Provider error rate',
    'installation',
    thresholdFields('Error-rate threshold', 'Recovery threshold')
  ],
  'provider.credential.failing': [
    'Provider credential failing',
    'installation',
    thresholdFields('Failure count threshold', 'Recovery threshold')
  ],
  'route.latency': ['Route latency', 'project', thresholdFields('Latency threshold ms', 'Recovery threshold ms')],
  'model.retirement': [
    'Model retirement',
    'project',
    [{ key: 'lead_days', label: 'Lead days', inputmode: 'numeric' }, cooldown]
  ],
  'runtime.install_failed': ['Runtime install failed', 'installation', [cooldown]],
  'worker.stale': ['Worker stale', 'installation', [cooldown]],
  'key.expiring': [
    'Key expiry or rotation due',
    'project',
    [{ key: 'lead_time_seconds', label: 'Lead time seconds', inputmode: 'numeric' }]
  ],
  'report.spend': ['Spend report', 'project'],
  'spend.spike': [
    'Daily spend spike',
    'project',
    [
      { key: 'baseline_days', label: 'Baseline days', inputmode: 'numeric' },
      { key: 'minimum_history_days', label: 'Minimum history days', inputmode: 'numeric' },
      { key: 'increase_percent', label: 'Increase percent', inputmode: 'decimal' },
      { key: 'minimum_increase', label: 'Minimum increase', inputmode: 'decimal' }
    ]
  ]
});

type Values = Partial<Record<FieldKey, string>>;
export type RuleConfigurationDraft = {
  [Event in RuleEvent]: { event: Event; values: Values } & (Event extends 'route.latency'
    ? { metric: 'ttft' | 'latency' }
    : Event extends 'report.spend'
      ? { period: 'daily' | 'weekly' | 'monthly' }
      : object);
}[RuleEvent];

type RuleIdentity = { name: string; destinationId: string; projectId: string };
export type RuleDraft = {
  [Event in RuleEvent]: Extract<RuleConfigurationDraft, { event: Event }> &
    RuleIdentity &
    (Event extends 'budget.threshold'
      ? {
          subjectKind: components['schemas']['BudgetSubjectKind'];
          subjectId: string;
          window: components['schemas']['BudgetWindowKind'];
          threshold: string;
        }
      : Event extends 'key.expiring'
        ? { subjectKind: 'api_key'; subjectId: string }
        : object);
}[RuleEvent];

export function newRuleDraft(
  event: RuleEvent,
  identity: RuleIdentity = { name: '', destinationId: '', projectId: '' }
): RuleDraft {
  const configuration = newRuleConfiguration(event);
  const fields = { name: identity.name, destinationId: identity.destinationId, projectId: identity.projectId };
  if (configuration.event === 'budget.threshold')
    return { ...configuration, ...fields, subjectKind: 'api_key', subjectId: '', window: 'month', threshold: '80' };
  if (configuration.event === 'key.expiring')
    return { ...configuration, ...fields, subjectKind: 'api_key', subjectId: '' };
  return { ...configuration, ...fields };
}

export function resetRuleDraft(draft: RuleDraft): RuleDraft {
  return { ...draft, name: '', destinationId: '', values: {}, ...('subjectId' in draft ? { subjectId: '' } : {}) };
}

function identityErrors(draft: RuleDraft): FieldErrors<RuleField> {
  return {
    name: required(draft.name.trim(), 'Enter a rule name.'),
    destinationId: required(draft.destinationId, 'Choose a destination.')
  };
}

function subjectErrors(draft: RuleDraft): FieldErrors<RuleField> {
  if (draft.event === 'key.expiring') return { subjectId: required(draft.subjectId, 'Choose an API key.') };
  if (draft.event !== 'budget.threshold') return {};
  const threshold = Number(draft.threshold);
  return {
    subjectId: required(draft.subjectId, 'Choose a budget subject.'),
    threshold:
      Number.isInteger(threshold) && threshold >= 1 && threshold <= 100
        ? undefined
        : 'Threshold must be a whole percentage from 1 to 100.'
  };
}

function ruleInput(draft: RuleDraft): CreateRuleInput {
  const base = { name: draft.name.trim(), event: draft.event, destination_id: draft.destinationId };
  if (draft.event === 'budget.threshold') {
    const projectId =
      draft.subjectKind === 'installation' || draft.subjectKind === 'organization'
        ? null
        : draft.subjectKind === 'project'
          ? draft.subjectId || draft.projectId || null
          : draft.projectId || null;
    return {
      ...base,
      project_id: projectId,
      subject_kind: draft.subjectKind,
      subject_id: draft.subjectId,
      window_kind: draft.window,
      threshold_percent: Number(draft.threshold)
    };
  }
  const values = configurationValues(draft);
  const configuration = Object.keys(values).length ? { configuration: values } : {};
  if (draft.event === 'key.expiring')
    return {
      ...base,
      ...configuration,
      project_id: draft.projectId || null,
      subject_kind: 'api_key',
      subject_id: draft.subjectId
    };
  return {
    ...base,
    ...configuration,
    ...(ruleEvents[draft.event].scope === 'project' ? { project_id: draft.projectId || null } : {})
  };
}

export function createRuleInput(draft: RuleDraft): Validation<CreateRuleInput, RuleField> {
  const checked = validated<CreateRuleInput, RuleField>(
    { ...identityErrors(draft), ...subjectErrors(draft), ...configurationErrors(draft) },
    () => ruleInput(draft)
  );
  if (draft.event !== 'spend.spike' || draft.projectId) return checked;
  return { ok: false, fieldErrors: checked.ok ? {} : checked.fieldErrors, formError: 'Choose a project.' };
}

type ParsedConfiguration = Record<string, string | number>;

export function newRuleConfiguration(
  event: RuleEvent,
  configuration: Readonly<Record<string, unknown>> = {}
): RuleConfigurationDraft {
  const values = Object.fromEntries(
    ruleEvents[event].fields.flatMap(({ key }) => {
      const value = configuration[key];
      return typeof value === 'string' || typeof value === 'number' ? [[key, String(value)]] : [];
    })
  );
  if (event === 'route.latency')
    return { event, values, metric: configuration.metric === 'latency' ? 'latency' : 'ttft' };
  if (event === 'report.spend')
    return {
      event,
      values,
      period: configuration.period === 'weekly' || configuration.period === 'monthly' ? configuration.period : 'daily'
    };
  return { event, values };
}

function configurationErrors(draft: RuleConfigurationDraft): FieldErrors<FieldKey> {
  return Object.fromEntries(
    ruleEvents[draft.event].fields.flatMap((field) => {
      const value = (draft.values[field.key] ?? '').trim();
      const error =
        value && field.inputmode === 'numeric'
          ? wholeNumber(value, {}, `${field.label} must be a whole number.`)
          : undefined;
      return error ? [[field.key, error]] : [];
    })
  );
}

function configurationValues(draft: RuleConfigurationDraft): ParsedConfiguration {
  return {
    ...Object.fromEntries(
      ruleEvents[draft.event].fields.flatMap((field) => {
        const value = (draft.values[field.key] ?? '').trim();
        return value ? [[field.key, field.inputmode === 'decimal' ? value : Number(value)]] : [];
      })
    ),
    ...(draft.event === 'route.latency' ? { metric: draft.metric } : {}),
    ...(draft.event === 'report.spend' ? { period: draft.period } : {})
  };
}

export function validateRuleChange(
  name: string,
  destinationId: string,
  draft: RuleConfigurationDraft
): Validation<UpdateRuleInput, RuleField> {
  return validated(configurationErrors(draft), () => ({
    name: name.trim(),
    destination_id: destinationId,
    configuration: configurationValues(draft)
  }));
}
