import type { Definition } from '#lib/domain/guardrails/api.js';
import { guardrailTypeLabel } from '#lib/domain/guardrails/labels.js';
import { stateTitle } from '#lib/format.js';
import type { components } from '#lib/management/schema.js';
import { PII_CATEGORIES, SECRET_CATEGORIES } from './definitionDraft';
import type { PolicyDraft } from './policyDraft';

type PolicyEntry = components['schemas']['GuardrailPolicyEntry'];

export type TemplateCheckSpec = {
  readonly key: string;
  readonly name: string;
  readonly type: Definition['type'];
  readonly configuration: Record<string, unknown>;
  readonly timeout_ms: number;
  readonly on_error: NonNullable<Definition['on_error']>;
};

export type TemplateEntrySpec = {
  readonly checkKey: string;
  readonly phase: PolicyEntry['phase'];
  readonly action: PolicyEntry['action'];
  readonly monitor: boolean;
  readonly mandatory: boolean;
};

export type PolicyTemplate = {
  readonly id: string;
  readonly title: string;
  readonly policyName: string;
  readonly description: string;
  readonly checks: readonly TemplateCheckSpec[];
  readonly entries: readonly TemplateEntrySpec[];
};

export type TemplateCheckStatus = {
  readonly check: TemplateCheckSpec;
  readonly status: 'ready' | 'missing' | 'conflict';
  readonly definition: Definition | null;
  readonly summary: string;
};

const BASELINE_PII_CHECK: TemplateCheckSpec = {
  key: 'baseline-pii',
  name: 'Baseline PII check',
  type: 'builtin.pii',
  configuration: { categories: ['pii.email', 'pii.phone'] },
  timeout_ms: 1000,
  on_error: 'fail_closed'
};

const STRICT_PII_CHECK: TemplateCheckSpec = {
  key: 'strict-pii',
  name: 'Strict PII check',
  type: 'builtin.pii',
  configuration: { categories: [...PII_CATEGORIES] },
  timeout_ms: 1000,
  on_error: 'fail_closed'
};

const SECRET_LEAK_CHECK: TemplateCheckSpec = {
  key: 'secret-leak',
  name: 'Secret leak check',
  type: 'builtin.secrets',
  configuration: { categories: [...SECRET_CATEGORIES] },
  timeout_ms: 1000,
  on_error: 'fail_closed'
};

const RESTRICTED_TOOLS_CHECK: TemplateCheckSpec = {
  key: 'restricted-tools',
  name: 'Restricted tools',
  type: 'builtin.tools',
  configuration: { deny: ['delete_resource'] },
  timeout_ms: 1000,
  on_error: 'fail_closed'
};

const CODE_EXECUTION_CHECK: TemplateCheckSpec = {
  key: 'code-execution',
  name: 'Code execution',
  type: 'builtin.code_execution',
  configuration: {},
  timeout_ms: 1000,
  on_error: 'fail_closed'
};

export const POLICY_TEMPLATES: readonly PolicyTemplate[] = [
  {
    id: 'baseline-pii',
    title: 'Baseline PII protection',
    policyName: 'Baseline PII protection',
    description: 'Redact email addresses and phone numbers on inputs and outputs.',
    checks: [BASELINE_PII_CHECK],
    entries: [
      { checkKey: BASELINE_PII_CHECK.key, phase: 'input', action: 'redact', monitor: false, mandatory: true },
      { checkKey: BASELINE_PII_CHECK.key, phase: 'output', action: 'redact', monitor: false, mandatory: true }
    ]
  },
  {
    id: 'strict-pii',
    title: 'Strict PII protection',
    policyName: 'Strict PII protection',
    description: 'Redact all 6 built-in PII detectors on inputs and outputs.',
    checks: [STRICT_PII_CHECK],
    entries: [
      { checkKey: STRICT_PII_CHECK.key, phase: 'input', action: 'redact', monitor: false, mandatory: true },
      { checkKey: STRICT_PII_CHECK.key, phase: 'output', action: 'redact', monitor: false, mandatory: true }
    ]
  },
  {
    id: 'secret-leak',
    title: 'Secret leak prevention',
    policyName: 'Secret leak prevention',
    description: 'Block leaked API keys, private keys, and cloud credentials.',
    checks: [SECRET_LEAK_CHECK],
    entries: [
      { checkKey: SECRET_LEAK_CHECK.key, phase: 'input', action: 'block', monitor: false, mandatory: true },
      { checkKey: SECRET_LEAK_CHECK.key, phase: 'output', action: 'block', monitor: false, mandatory: true }
    ]
  },
  {
    id: 'full-dlp',
    title: 'Full data-loss prevention',
    policyName: 'Full data-loss prevention',
    description: 'Combine all 6 PII detectors and all 11 secret detectors in one policy.',
    checks: [STRICT_PII_CHECK, SECRET_LEAK_CHECK],
    entries: [
      { checkKey: STRICT_PII_CHECK.key, phase: 'input', action: 'redact', monitor: false, mandatory: true },
      { checkKey: STRICT_PII_CHECK.key, phase: 'output', action: 'redact', monitor: false, mandatory: true },
      { checkKey: SECRET_LEAK_CHECK.key, phase: 'input', action: 'block', monitor: false, mandatory: true },
      { checkKey: SECRET_LEAK_CHECK.key, phase: 'output', action: 'block', monitor: false, mandatory: true }
    ]
  },
  {
    id: 'agent-tool-guard',
    title: 'Agent tool guard',
    policyName: 'Agent tool guard',
    description: 'Block restricted tool calls and code execution on model outputs.',
    checks: [RESTRICTED_TOOLS_CHECK, CODE_EXECUTION_CHECK],
    entries: [
      { checkKey: RESTRICTED_TOOLS_CHECK.key, phase: 'output', action: 'block', monitor: false, mandatory: true },
      { checkKey: CODE_EXECUTION_CHECK.key, phase: 'output', action: 'block', monitor: false, mandatory: true }
    ]
  }
];

function normalizedName(value: string): string {
  return value.trim().toLowerCase();
}

export function findMatchingDefinition(
  check: Pick<TemplateCheckSpec, 'name' | 'type'>,
  projectId: string,
  definitions: readonly Definition[]
): Definition | null {
  if (!projectId) return null;
  const targetName = normalizedName(check.name);
  const matches = definitions.filter(
    (definition) =>
      !definition.retired_at &&
      definition.project_id === projectId &&
      definition.type === check.type &&
      normalizedName(definition.name) === targetName
  );
  if (matches.length === 0) return null;
  return matches.find((definition) => Boolean(definition.active_revision_id)) ?? matches[0];
}

function matchesTemplate(check: TemplateCheckSpec, definition: Definition): boolean {
  if (definition.active_revision_id && definition.active_revision_id !== definition.revision_id) return false;
  if (definition.on_error !== check.on_error || definition.timeout_ms !== check.timeout_ms) return false;
  const config = definition.configuration;
  if (!config || Object.keys(config).length !== Object.keys(check.configuration).length) return false;
  // All nonempty built-in template settings are unordered lists of strings.
  return Object.entries(check.configuration).every(([key, expected]) => {
    const actual = config[key];
    return (
      Array.isArray(expected) &&
      Array.isArray(actual) &&
      actual.length === expected.length &&
      expected.every((value) => actual.includes(value))
    );
  });
}

function summarizeCheckActions(template: PolicyTemplate, check: TemplateCheckSpec): string {
  const actions = [
    ...new Set(
      template.entries.filter((entry) => entry.checkKey === check.key).map((entry) => stateTitle(entry.action))
    )
  ];
  const typeLabel = guardrailTypeLabel(check.type);
  return actions.length ? `${typeLabel} · ${actions.join(', ')}` : typeLabel;
}

export function resolveTemplateChecks(
  template: PolicyTemplate,
  projectId: string,
  definitions: readonly Definition[]
): TemplateCheckStatus[] {
  return template.checks.map((check) => {
    const definition = findMatchingDefinition(check, projectId, definitions);
    // The list contains only the latest configuration. An older active revision
    // cannot be certified as matching a template from its name alone.
    const conflict = definition
      ? !matchesTemplate(check, definition)
      : definitions.some(
          (item) =>
            !item.retired_at &&
            item.project_id === projectId &&
            normalizedName(item.name) === normalizedName(check.name)
        );
    return {
      check,
      status: conflict ? 'conflict' : definition ? 'ready' : 'missing',
      definition,
      summary: summarizeCheckActions(template, check)
    };
  });
}

export function buildPolicyDraftFromTemplate(
  template: PolicyTemplate,
  projectId: string,
  resolvedChecks: Readonly<Record<string, Definition>>
): PolicyDraft {
  return {
    name: template.policyName,
    project: projectId,
    entries: template.entries.map((entry) => {
      const definition = resolvedChecks[entry.checkKey];
      if (!definition) {
        throw new Error(`Missing resolved check "${entry.checkKey}" for template "${template.id}"`);
      }
      return {
        guardrail_id: definition.id,
        revision_id: definition.active_revision_id || definition.revision_id,
        phase: entry.phase,
        action: entry.action,
        monitor: entry.monitor,
        mandatory: entry.mandatory
      };
    })
  };
}
