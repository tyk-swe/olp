import { onDestroy } from 'svelte';

export const SEARCH_DEBOUNCE_MS = 250;

export function debouncedSearch(apply: () => void) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const cancel = () => {
    if (timer === undefined) return;
    clearTimeout(timer);
    timer = undefined;
  };
  onDestroy(cancel);
  return {
    schedule() {
      cancel();
      timer = setTimeout(() => {
        timer = undefined;
        apply();
      }, SEARCH_DEBOUNCE_MS);
    },
    applyNow() {
      cancel();
      apply();
    },
    cancel
  };
}
