import { describe, expect, it } from 'vitest';
import { validateSaml } from './samlDraft.js';

describe('samlDraft helpers', () => {
  it('rejects non-array JSON in validateSaml', () => {
    const result = validateSaml({
      enabled: true,
      metadata: '<EntityDescriptor />',
      email: 'email',
      groups: 'groups',
      display: 'name',
      defaultRole: 'viewer',
      emailMappings: '{"claim_value":"a@b.com","role":"owner"}',
      groupMappings: '[]',
      rotate: false
    });
    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.fieldErrors.emailMappings).toBe('Role mappings must be a JSON array.');
    }
  });
});
