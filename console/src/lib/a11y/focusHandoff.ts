import { tick } from 'svelte';

export type FocusTarget = HTMLElement | null | undefined | (() => HTMLElement | null | undefined);

export type FocusHandoffOptions = {
  /** Element or container that is about to unmount (or triggered the unmount). */
  origin?: Element | null;
  /** Passed to `HTMLElement.focus({ preventScroll })`. */
  preventScroll?: boolean;
};

function resolveTarget(target: FocusTarget): HTMLElement | null {
  const resolved = typeof target === 'function' ? target() : target;
  return resolved instanceof HTMLElement ? resolved : null;
}

function isFocusable(element: Element | null | undefined): element is HTMLElement {
  if (!(element instanceof HTMLElement) || !element.isConnected) return false;
  if (
    'disabled' in element &&
    Boolean((element as HTMLButtonElement | HTMLInputElement | HTMLSelectElement).disabled)
  ) {
    return false;
  }
  if (element.hasAttribute('disabled') || element.getAttribute('aria-disabled') === 'true') {
    return false;
  }
  if (element.hidden || element.closest('[hidden], [inert]')) {
    return false;
  }
  return true;
}

function canTransferFocus(origin?: Element | null): boolean {
  if (typeof document === 'undefined') return false;
  const active = document.activeElement;
  if (!active || active === document.body || active === document.documentElement || !active.isConnected) {
    return true;
  }
  return Boolean(origin && origin.contains(active));
}

function focusElement(element: HTMLElement, preventScroll?: boolean): HTMLElement {
  if (preventScroll !== undefined) {
    element.focus({ preventScroll });
  } else {
    element.focus();
  }
  return element;
}

function focusFirstAvailable(targets: readonly FocusTarget[], preventScroll?: boolean): HTMLElement | null {
  for (const candidate of targets) {
    const element = resolveTarget(candidate);
    if (!isFocusable(element)) continue;
    return focusElement(element, preventScroll);
  }
  return null;
}

/**
 * Waits for Svelte to flush pending DOM updates and moves focus to the first
 * connected, enabled target when focus was inside `origin` or fell back to
 * `document.body`.
 */
export async function restoreFocusAfterUnmount(
  targets: FocusTarget | readonly FocusTarget[],
  options: FocusHandoffOptions = {}
): Promise<HTMLElement | null> {
  if (!canTransferFocus(options.origin)) return null;
  await tick();
  if (!canTransferFocus(options.origin)) return null;
  const list = Array.isArray(targets) ? targets : [targets];
  return focusFirstAvailable(list, options.preventScroll);
}

/**
 * Waits for Svelte to flush a list item removal and moves focus to the next
 * remaining control at `Math.min(index, remaining.length - 1)`, or falls back
 * to `fallback` when no sibling controls remain.
 */
export async function focusAfterRemoval(options: {
  index: number;
  getItems: () => Iterable<HTMLElement> | ArrayLike<HTMLElement> | null | undefined;
  fallback?: FocusTarget | readonly FocusTarget[];
  origin?: Element | null;
  preventScroll?: boolean;
}): Promise<HTMLElement | null> {
  if (!canTransferFocus(options.origin)) return null;
  await tick();
  if (!canTransferFocus(options.origin)) return null;

  const rawItems = options.getItems();
  const items = rawItems ? Array.from(rawItems).filter(isFocusable) : [];
  if (items.length > 0) {
    const nextIndex = Math.max(0, Math.min(options.index, items.length - 1));
    return focusElement(items[nextIndex], options.preventScroll);
  }

  if (!options.fallback) return null;
  const fallbacks = Array.isArray(options.fallback) ? options.fallback : [options.fallback];
  return focusFirstAvailable(fallbacks, options.preventScroll);
}
