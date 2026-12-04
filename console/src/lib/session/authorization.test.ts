import { describe, expect, it } from 'vitest';
import { FIXED_ROLES } from '#lib/management/enums.js';
import {
  MANAGEMENT_REQUIREMENTS,
  type ManagementRoute
} from '#lib/management/requirements.js';
import { allows, holds, type Grant } from './authorization';
import { isFixedRole } from './fixedRole';

function findRoute(
  predicate: (
    requirement: (typeof MANAGEMENT_REQUIREMENTS)[ManagementRoute]
  ) => boolean
): ManagementRoute {
  const entry = Object.entries(MANAGEMENT_REQUIREMENTS).find(([, req]) =>
    predicate(req)
  );
  if (!entry) throw new Error('Expected matching route in requirements');
  return entry[0] as ManagementRoute;
}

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
    const publicRoute = findRoute((req) => req.public);
    const emptyGrant: Grant = { operations: [], access_scope: 'assigned' };
    expect(allows(null, publicRoute)).toBe(false);
    expect(allows(undefined, publicRoute)).toBe(false);
    expect(allows(emptyGrant, publicRoute)).toBe(true);
  });

  it('requires every operation in a user alternative and global scope for installation routes', () => {
    const installationRoute = findRoute(
      (req) =>
        !req.public &&
        req.alternatives.length > 0 &&
        req.alternatives.every(
          (alt) =>
            alt.kind === 'user' && alt.installation && alt.operations.length > 0
        )
    );
    const requiredOps =
      MANAGEMENT_REQUIREMENTS[installationRoute].alternatives[0]!.operations;

    expect(
      allows(
        { operations: requiredOps, access_scope: 'global' },
        installationRoute
      )
    ).toBe(true);
    expect(
      allows(
        { operations: requiredOps, access_scope: 'assigned' },
        installationRoute
      )
    ).toBe(false);
    expect(
      allows(
        { operations: requiredOps.slice(1), access_scope: 'global' },
        installationRoute
      )
    ).toBe(false);
  });

  it('evaluates holds for management operations', () => {
    const globalReadOnly: Grant = {
      operations: ['read'],
      access_scope: 'global'
    };
    const sessionAdmin: Grant = {
      operations: ['manage_sessions'],
      access_scope: 'assigned'
    };

    expect(holds(null, 'read')).toBe(false);
    expect(holds(globalReadOnly, 'read')).toBe(true);
    expect(holds(globalReadOnly, 'manage_sessions')).toBe(false);
    expect(holds(sessionAdmin, 'manage_sessions')).toBe(true);
  });
});
