import { describe, expect, it } from 'vitest';
import type { Definition } from '#lib/domain/guardrails/api.js';
import type { Policy } from './api.js';
import { createGuardrailNameResolver } from './nameResolver.js';

const definition = {
  id: '00000000-0000-4000-8000-000000000001',
  name: 'PII Redactor',
  revision: 3,
  revision_id: '00000000-0000-4000-8000-000000000101',
  active_revision_id: '00000000-0000-4000-8000-000000000101'
} as unknown as Definition;

const policy = {
  policy_id: '00000000-0000-4000-8000-000000000002',
  name: 'Production PII & Secrets',
  revision: 4,
  revision_id: '00000000-0000-4000-8000-000000000201',
  active_revision_id: '00000000-0000-4000-8000-000000000201'
} as unknown as Policy;

describe('createGuardrailNameResolver', () => {
  it('resolves policy and check names with matching revision numbers', () => {
    const resolver = createGuardrailNameResolver([definition], [policy]);

    expect(resolver.resolvePolicy(policy.policy_id, policy.revision_id)).toEqual({
      name: 'Production PII & Secrets',
      revision: 4,
      resolved: true
    });
    expect(resolver.resolveCheck(definition.id, definition.revision_id)).toEqual({
      name: 'PII Redactor',
      revision: 3,
      resolved: true
    });
  });

  it('resolves policy and check names when referencing an older pinned revision', () => {
    const resolver = createGuardrailNameResolver([definition], [policy]);

    expect(resolver.resolvePolicy(policy.policy_id, 'older-policy-revision')).toEqual({
      name: 'Production PII & Secrets',
      revision: null,
      resolved: true
    });
    expect(resolver.resolveCheck(definition.id, 'older-check-revision')).toEqual({
      name: 'PII Redactor',
      revision: null,
      resolved: true
    });
  });

  it('returns clean human-readable fallback labels when RBAC hides referenced entities', () => {
    const resolver = createGuardrailNameResolver([], []);

    expect(resolver.resolvePolicy('hidden-policy-id', 'hidden-policy-rev')).toEqual({
      name: 'Restricted policy',
      revision: null,
      resolved: false
    });
    expect(resolver.resolveCheck('hidden-check-id', 'hidden-check-rev')).toEqual({
      name: 'Restricted check',
      revision: null,
      resolved: false
    });
  });
});
