import type { ManagementRoute } from '#lib/management/requirements.js';
import { allows } from '#lib/session/authorization.js';
import type { FixedRole } from '#lib/session/authorization.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import type { AuthenticatedUser } from '#lib/session/state.js';

export type RoleAccess = {
  readonly user: AuthenticatedUser | null;
  readonly role: FixedRole | null;
  readonly globalScope: boolean;
  allows(route: ManagementRoute): boolean;
};

export function useRole(): RoleAccess {
  let snapshot = $state.raw(authLifecycle.snapshot());

  $effect(() =>
    authLifecycle.subscribe((next) => {
      snapshot = next;
    })
  );

  return {
    get user() {
      return snapshot.user;
    },
    get role() {
      return snapshot.user?.role ?? null;
    },
    get globalScope() {
      return snapshot.user?.access_scope !== 'assigned';
    },
    allows(route: ManagementRoute) {
      return allows(snapshot.user, route);
    }
  };
}
