import { parseJsonObject } from '#lib/editing/json.js';
import { captureResult } from '#lib/editing/result.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { nativeObject, type NativeObject } from '#lib/nativeJson.js';
import { parseManagementJSON } from '#lib/management/nativeResponse.js';
import type { Definition } from '#lib/domain/guardrails/api.js';

export type DefinitionDraft = {
  name: string;
  project: string;
  type: Definition['type'];
  configuration: string;
  credentialID: string;
  timeout: number;
  egress: boolean;
  onError: NonNullable<Definition['on_error']>;
  creatingCredential: boolean;
};

export type DefinitionField = 'name' | 'project' | 'timeout' | 'egress';

export const definitionServerFields: Readonly<Record<string, DefinitionField>> = {
  name: 'name',
  project_id: 'project',
  timeout_ms: 'timeout'
};

export const PII_CATEGORIES = [
  'pii.email',
  'pii.phone',
  'pii.payment_card',
  'pii.iban',
  'pii.us_ssn',
  'pii.ip_address'
] as const;

export const SECRET_CATEGORIES = [
  'secret.private_key',
  'secret.jwt',
  'secret.aws_access_key',
  'secret.google_cloud',
  'secret.azure',
  'secret.github',
  'secret.gitlab',
  'secret.slack',
  'secret.stripe',
  'secret.openai',
  'secret.anthropic'
] as const;

export type RegexRule = { id: string; pattern: string; replacement?: string };

const internalTypes: readonly Definition['type'][] = [
  'model',
  'semantic_guard',
  'decision_model',
  'typesafe',
  'plugin'
];

export function externalDefinition(type: Definition['type']) {
  return !type.startsWith('builtin.') && !internalTypes.includes(type);
}

export function definitionTemplateObject(type: Definition['type']): Record<string, unknown> {
  switch (type) {
    case 'builtin.keywords':
      return { words: ['restricted'] };
    case 'builtin.regex':
      return { rules: [{ id: 'custom_rule', pattern: 'secret-[0-9]+' }] };
    case 'builtin.pii':
      return { categories: ['pii.email', 'pii.phone'] };
    case 'builtin.secrets':
      return { categories: ['secret.aws_access_key', 'secret.private_key'] };
    case 'builtin.schema':
      return { schema: { type: 'object', required: ['ok'], properties: { ok: { type: 'boolean' } } } };
    case 'builtin.tools':
      return { deny: ['delete_resource'] };
    case 'builtin.code_execution':
      return {};
    case 'builtin.tool_permission':
      return { rules: [] };
    case 'model':
    case 'decision_model':
      return { route: 'moderation-model', rule: { pointer: '/flagged', equals: true, category: 'policy.violation' } };
    case 'semantic_guard':
      return {
        route: 'embeddings-route',
        semantic: { category: 'policy.topic', threshold: 0.8, utterances: ['restricted topic example'] }
      };
    case 'plugin':
      return { id: 'my-plugin', version: 'sha256:0000000000000000000000000000000000000000000000000000000000000000' };
    case 'typesafe':
      return { route: 'classifier-route' };
    default:
      return { endpoint: 'https://guardrail.example.com/evaluate' };
  }
}

export function definitionTemplate(type: Definition['type']): string {
  return JSON.stringify(definitionTemplateObject(type), null, 2);
}

export function readGuardrailConfig(configuration: string): Record<string, unknown> | null {
  return parseJsonObject(configuration);
}

export function mergeGuardrailConfig(configuration: string, patch: Record<string, unknown>): string {
  const base = { ...(parseJsonObject(configuration) ?? {}) };
  for (const [key, val] of Object.entries(patch)) {
    if (val === undefined) delete base[key];
    else base[key] = val;
  }
  return JSON.stringify(base, null, 2);
}

export function readStringList(config: Record<string, unknown> | null, key: string): string[] {
  const raw = config?.[key];
  return Array.isArray(raw) ? raw.filter((item): item is string => typeof item === 'string') : [];
}

export function readRegexRules(config: Record<string, unknown> | null): RegexRule[] {
  const raw = config?.rules;
  if (!Array.isArray(raw)) return [];
  return raw
    .filter(
      (item): item is Record<string, unknown> => typeof item === 'object' && item !== null && !Array.isArray(item)
    )
    .map((item) => ({
      id: typeof item.id === 'string' ? item.id : '',
      pattern: typeof item.pattern === 'string' ? item.pattern : '',
      ...(typeof item.replacement === 'string' ? { replacement: item.replacement } : {})
    }));
}

export function definitionDraft(value: Definition | null, fallbackProject = ''): DefinitionDraft {
  const type = value?.type ?? 'builtin.keywords';
  return {
    name: value?.name ?? '',
    project: value?.project_id ?? fallbackProject,
    type,
    configuration: JSON.stringify(value?.configuration ?? definitionTemplateObject(type), null, 2),
    credentialID: typeof value?.configuration?.credential_ref === 'string' ? value.configuration.credential_ref : '',
    timeout: value?.timeout_ms ?? 1000,
    egress: value?.configuration?.content_egress === true,
    onError: value?.on_error ?? 'fail_closed',
    creatingCredential: false
  };
}

function validateDefinitionConfiguration(configuration: string): Validation<NativeObject, never> {
  const parsed = captureResult(() => parseManagementJSON(configuration));
  if (!parsed.ok) return formProblem('Enter valid JSON for the configuration.');
  if (!nativeObject(parsed.value)) return formProblem('Configuration must be a JSON object.');
  return { ok: true, value: parsed.value };
}

export function validateDefinition(draft: DefinitionDraft): Validation<NativeObject, DefinitionField> {
  return validateDefinitionConfiguration(draft.configuration);
}
