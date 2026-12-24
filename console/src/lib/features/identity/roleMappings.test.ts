import { describe, expect, it } from 'vitest';
import { parseRoleMappingJson, readRoleMappingRows, serializeRoleMappingRows } from './roleMappings';

describe('roleMappings helpers', () => {
  it('parses valid role mapping JSON arrays and preserves unknown keys', () => {
    const input = JSON.stringify([
      { claim_value: 'alice@example.com', role: 'owner', source: 'idp' },
      { claim_value: 'platform-team', role: 'operator' }
    ]);

    const parsed = parseRoleMappingJson(input);
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;
    expect(parsed.value).toEqual([
      { claim_value: 'alice@example.com', role: 'owner', source: 'idp' },
      { claim_value: 'platform-team', role: 'operator' }
    ]);

    const rows = readRoleMappingRows(input);
    expect(rows).toEqual([
      { claimValue: 'alice@example.com', role: 'owner', extra: { source: 'idp' } },
      { claimValue: 'platform-team', role: 'operator', extra: {} }
    ]);

    expect(JSON.parse(serializeRoleMappingRows(rows!))).toEqual([
      { claim_value: 'alice@example.com', role: 'owner', source: 'idp' },
      { claim_value: 'platform-team', role: 'operator' }
    ]);
  });

  it('rejects invalid JSON, non-array JSON, missing claim_value, and invalid roles', () => {
    expect(parseRoleMappingJson('[').ok).toBe(false);

    const nonArray = parseRoleMappingJson('{"claim_value":"a@b.com","role":"owner"}');
    expect(nonArray).toEqual({ ok: false, error: 'Role mappings must be a JSON array.' });

    const invalidRole = parseRoleMappingJson('[{"claim_value":"a@b.com","role":"superadmin"}]');
    expect(invalidRole).toEqual({ ok: false, error: 'Mapping “a@b.com” has an invalid fixed role.' });
    expect(readRoleMappingRows('[{"claim_value":"a@b.com","role":"superadmin"}]')).toBeNull();

    const missingClaim = parseRoleMappingJson('[{"claim_value":"  ","role":"viewer"}]');
    expect(missingClaim).toEqual({ ok: false, error: 'Mapping 1 must include a claim_value.' });
  });

  it('omits blank claim rows when serializing', () => {
    const json = serializeRoleMappingRows([
      { claimValue: '  ', role: 'viewer', extra: {} },
      { claimValue: 'dev@example.com', role: 'developer', extra: { priority: 1 } }
    ]);
    expect(JSON.parse(json)).toEqual([{ claim_value: 'dev@example.com', role: 'developer', priority: 1 }]);
  });
});
