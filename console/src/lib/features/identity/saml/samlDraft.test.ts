import { describe, expect, it } from 'vitest';
import {
  formatSamlRoleMappingLines,
  parseSamlRoleMappingLines,
  syncSamlMappingsFromLines,
  validateSaml
} from './samlDraft.js';

describe('samlDraft helpers', () => {
  it('parses and formats claim-value=role lines', () => {
    const parsed = parseSamlRoleMappingLines('alice@example.com = owner\nbob@example.com=operator\n\n');
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;
    expect(parsed.value).toEqual([
      { claim_value: 'alice@example.com', role: 'owner' },
      { claim_value: 'bob@example.com', role: 'operator' }
    ]);

    expect(formatSamlRoleMappingLines(JSON.stringify(parsed.value))).toBe(
      'alice@example.com=owner\nbob@example.com=operator'
    );
  });

  it('reports line syntax errors on invalid claim-value=role entries', () => {
    const parsed = parseSamlRoleMappingLines('missing-equals');
    expect(parsed.ok).toBe(false);
    if (!parsed.ok) {
      expect(parsed.formError).toContain('claim-value=role');
    }
  });

  it('preserves unknown properties on existing mapping objects when syncing from lines', () => {
    const existing = JSON.stringify([
      { claim_value: 'eng', role: 'operator', priority: 10, source: 'idp' },
      { claim_value: 'ops', role: 'owner' }
    ]);

    const synced = syncSamlMappingsFromLines('eng=owner\nsec=viewer', existing);
    expect(synced.ok).toBe(true);
    if (!synced.ok) return;
    expect(JSON.parse(synced.json)).toEqual([
      { claim_value: 'eng', role: 'owner', priority: 10, source: 'idp' },
      { claim_value: 'sec', role: 'viewer' }
    ]);
  });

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
