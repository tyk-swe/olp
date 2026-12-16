import { describe, expect, it } from 'vitest';
import { FIXED_ROLES } from '#lib/management/enums.js';
import { allows, holds, isFixedRole, type Grant } from './authorization';

describe('authorization policy', () => {
  it('recognizes only the declared fixed roles', () => {
    for (const role of FIXED_ROLES) {
      expect(isFixedRole(role)).toBe(true);
    }
    expect(isFixedRole('admin')).toBe(false);
    expect(isFixedRole(null)).toBe(false);
    expect(isFixedRole(42)).toBe(false);
  });

  it('denies null and undefined grants and admits public routes for any signed-in grant', () => {
    const publicRoute = 'GET /api/v1/branding';
    const emptyGrant: Grant = { operations: [], access_scope: 'assigned' };
    expect(allows(null, publicRoute)).toBe(false);
    expect(allows(undefined, publicRoute)).toBe(false);
    expect(allows(emptyGrant, publicRoute)).toBe(true);
  });

  it('requires both read permission and global scope to view the audit log', () => {
    const route = 'GET /api/v1/audit';
    expect(allows({ operations: ['read'], access_scope: 'global' }, route)).toBe(true);
    expect(allows({ operations: ['read'], access_scope: 'assigned' }, route)).toBe(false);
    expect(allows({ operations: [], access_scope: 'global' }, route)).toBe(false);
  });

  it('denies machine-only routes even with the matching operation', () => {
    expect(allows({ operations: ['access'], access_scope: 'global' }, 'GET /scim/v2/Users')).toBe(false);
  });

  it('evaluates holds for management operations', () => {
    const globalReadOnly: Grant = { operations: ['read'], access_scope: 'global' };
    const sessionAdmin: Grant = { operations: ['manage_sessions'], access_scope: 'assigned' };

    expect(holds(null, 'read')).toBe(false);
    expect(holds(globalReadOnly, 'read')).toBe(true);
    expect(holds(globalReadOnly, 'manage_sessions')).toBe(false);
    expect(holds(sessionAdmin, 'manage_sessions')).toBe(true);
  });
});
