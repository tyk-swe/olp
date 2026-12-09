import { validated, type Validation } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import type { Policy } from './api';

export type PolicyDraft = { name: string; project: string; entries: components['schemas']['GuardrailPolicyEntry'][] };

export type PolicyField = 'name' | 'project';

export const policyServerFields: Readonly<Record<string, PolicyField>> = { name: 'name', project_id: 'project' };

export function policyDraft(value: Policy | null, fallbackProject = ''): PolicyDraft {
  return {
    name: value?.name ?? '',
    project: value?.project_id ?? fallbackProject,
    entries: value?.entries.map((entry) => ({ ...entry })) ?? []
  };
}

export function validatePolicy(
  draft: PolicyDraft
): Validation<components['schemas']['GuardrailPolicyInput'], PolicyField> {
  return validated({}, () => ({ name: draft.name, entries: draft.entries.map((entry) => ({ ...entry })) }));
}
