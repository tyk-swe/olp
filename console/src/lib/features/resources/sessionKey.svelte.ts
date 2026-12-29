import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { authLifecycle } from '#lib/session/lifecycle.js';

let credential = $state('');
let unsubscribe: (() => void) | undefined;

function clear() {
  credential = '';
  unsubscribe?.();
  unsubscribe = undefined;
}

/**
 * Keep the key in memory across drawers. The watcher must outlive them so even
 * signing out and back in as the same user while all drawers are closed clears it.
 */
export const resourceSessionKey = {
  get value(): string {
    return credential;
  },
  set value(next: string) {
    if (!next) {
      clear();
      return;
    }
    unsubscribe ??= authLifecycle.onPrincipalChange(clear);
    credential = next;
  },
  clear
};

export function useResourceSessionKey(onReset: () => void) {
  usePrincipalLifetime(onReset);
  return resourceSessionKey;
}
