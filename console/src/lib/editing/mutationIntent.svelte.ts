import { onDestroy } from 'svelte';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { MutationIntent, MutationIntents } from './mutationIntent';

export function useMutationIntent() {
  const intent = new MutationIntent();
  usePrincipalLifetime(() => intent.reset());
  return intent;
}

export function useMutationIntents() {
  const intents = new MutationIntents();
  usePrincipalLifetime(() => intents.reset());
  return intents;
}

export function usePrincipalLifetime(reset: () => void) {
  let epoch = 0;
  let active = true;
  const retire = () => {
    epoch += 1;
    reset();
  };
  const unsubscribe = authLifecycle.onPrincipalChange(retire);
  onDestroy(() => {
    active = false;
    unsubscribe();
    retire();
  });
  return () => {
    const currentEpoch = epoch;
    return () => active && currentEpoch === epoch;
  };
}
