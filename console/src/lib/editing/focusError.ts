import { tick } from 'svelte';

export async function focusFormError(root: HTMLElement | null | undefined) {
  if (!root) return;
  await tick();
  if (!root.isConnected) return;
  const invalid = root.querySelector<HTMLElement>('[aria-invalid="true"]:not(:disabled)');
  const summary = root.querySelector<HTMLElement>('[data-error-summary]');
  const target = invalid ?? summary;
  target?.closest('details')?.toggleAttribute('open', true);
  target?.focus();
}

export function focusErrorSummary(node: HTMLElement) {
  let mounted = true;
  void tick().then(() => {
    if (mounted && node.isConnected) node.focus();
  });
  return {
    destroy() {
      mounted = false;
    }
  };
}
