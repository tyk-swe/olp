import { confirmAction } from '#lib/components/confirm.js';
import { useAction } from '#lib/editing/action.svelte.js';
import { logout } from '#lib/session/api.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { revokeSession, type Session } from './api.js';

export function useEndSession(afterRevoke: (active: () => boolean) => Promise<void>) {
  const revoke = useAction();
  const exit = useAction(undefined, 'authentication');

  return {
    get busy() {
      return revoke.busy || exit.busy;
    },
    get key() {
      return revoke.key || exit.key;
    },
    get error() {
      return revoke.error || exit.error;
    },
    async end({ id, current }: Session) {
      if (revoke.busy || exit.busy) return;
      const confirmed = await confirmAction({
        title: current ? 'Sign out here?' : 'Sign out that session?',
        body: current ? 'You’ll go back to the sign-in page.' : 'Whoever is using it is signed out right away.',
        confirmLabel: 'Sign out',
        danger: true
      });
      if (!confirmed) return;
      if (current) {
        await exit.run(() => authLifecycle.endCurrentSession(logout), undefined, { key: id });
        return;
      }
      await revoke.run(
        () => revokeSession(id),
        (_value, active) => afterRevoke(active),
        { key: id, fallback: 'The session could not be revoked.' }
      );
    }
  };
}
