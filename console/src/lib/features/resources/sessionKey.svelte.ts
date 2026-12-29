import { onDestroy } from 'svelte';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { authLifecycle } from '#lib/session/lifecycle.js';

let sessionInferenceApiKey = $state('');
let sessionKeyPrincipal = '';

function currentPrincipalPartition(): string {
  const user = authLifecycle.snapshot().user;
  return user ? authLifecycle.principalPartition(user) : '';
}

function syncPrincipal(): void {
  const next = currentPrincipalPartition();
  if (next !== sessionKeyPrincipal) {
    sessionKeyPrincipal = next;
    sessionInferenceApiKey = '';
  }
}

/**
 * In-memory session-scoped inference API key shared across managed-agent and
 * native resource actions. Never persisted to storage or URL parameters and
 * automatically cleared whenever the signed-in principal changes.
 */
export const resourceSessionKey = {
  get value(): string {
    syncPrincipal();
    return sessionInferenceApiKey;
  },
  set value(next: string) {
    sessionKeyPrincipal = currentPrincipalPartition();
    sessionInferenceApiKey = next;
  },
  clear(): void {
    sessionKeyPrincipal = currentPrincipalPartition();
    sessionInferenceApiKey = '';
  }
};

export function useResourceSessionKey(onReset?: () => void) {
  syncPrincipal();
  const stopPrincipalWatch = authLifecycle.onPrincipalChange(() => {
    syncPrincipal();
  });
  onDestroy(stopPrincipalWatch);
  if (onReset) {
    usePrincipalLifetime(onReset);
  }
  return resourceSessionKey;
}
