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

export function definitionDraft(value: Definition | null, fallbackProject = ''): DefinitionDraft {
  return {
    name: value?.name ?? '',
    project: value?.project_id ?? fallbackProject,
    type: value?.type ?? 'builtin.keywords',
    configuration: JSON.stringify(value?.configuration ?? { words: ['restricted'] }, null, 2),
    credentialID: typeof value?.configuration?.credential_ref === 'string' ? value.configuration.credential_ref : '',
    timeout: value?.timeout_ms ?? 1000,
    egress: value?.configuration?.content_egress === true,
    onError: value?.on_error ?? 'fail_closed',
    creatingCredential: false
  };
}

export function validateDefinitionConfiguration(configuration: string): Validation<NativeObject, never> {
  const parsed = captureResult(() => parseManagementJSON(configuration));
  if (!parsed.ok) return formProblem('Enter valid JSON for the configuration.');
  if (!nativeObject(parsed.value)) return formProblem('Configuration must be a JSON object.');
  return { ok: true, value: parsed.value };
}

export function validateDefinition(draft: DefinitionDraft): Validation<NativeObject, DefinitionField> {
  return validateDefinitionConfiguration(draft.configuration);
}
