import { describe, expect, it } from 'vitest';
import { parseRoleMappingLines } from './roleMappings.js';

describe('parseRoleMappingLines', () => {
  it('parses valid claim-value=role lines and trims surrounding whitespace', () => {
    const parsed = parseRoleMappingLines('  alice@example.com = owner  \nbob@example.com=operator\ncharlie=viewer');
    expect(parsed).toEqual({
      ok: true,
      value: [
        { claim_value: 'alice@example.com', role: 'owner' },
        { claim_value: 'bob@example.com', role: 'operator' },
        { claim_value: 'charlie', role: 'viewer' }
      ]
    });
  });

  it('ignores blank and whitespace-only lines', () => {
    expect(parseRoleMappingLines('')).toEqual({ ok: true, value: [] });
    expect(parseRoleMappingLines('   \n\t\n  ')).toEqual({ ok: true, value: [] });
    expect(parseRoleMappingLines('\n  eng = operator \n\n  ops = viewer \n')).toEqual({
      ok: true,
      value: [
        { claim_value: 'eng', role: 'operator' },
        { claim_value: 'ops', role: 'viewer' }
      ]
    });
  });

  it('splits on the last equals sign when claim values contain equals signs', () => {
    const parsed = parseRoleMappingLines('cn=admins,ou=groups,dc=example,dc=com = operator');
    expect(parsed).toEqual({
      ok: true,
      value: [{ claim_value: 'cn=admins,ou=groups,dc=example,dc=com', role: 'operator' }]
    });
  });

  it('rejects lines missing an equals sign or a claim value', () => {
    expect(parseRoleMappingLines('missing-equals')).toEqual({
      ok: false,
      fieldErrors: {},
      formError: 'Mapping “missing-equals” must use claim-value=role.'
    });
    expect(parseRoleMappingLines('=owner')).toEqual({
      ok: false,
      fieldErrors: {},
      formError: 'Mapping “=owner” must use claim-value=role.'
    });
  });

  it('rejects lines with an invalid fixed role', () => {
    expect(parseRoleMappingLines('alice@example.com=superadmin')).toEqual({
      ok: false,
      fieldErrors: {},
      formError: 'Mapping “alice@example.com=superadmin” has an invalid fixed role.'
    });
    expect(parseRoleMappingLines('alice@example.com=')).toEqual({
      ok: false,
      fieldErrors: {},
      formError: 'Mapping “alice@example.com=” has an invalid fixed role.'
    });
  });
});
