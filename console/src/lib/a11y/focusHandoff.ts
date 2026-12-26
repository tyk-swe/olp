import { tick } from 'svelte';
import type { ActionReturn } from 'svelte/action';

export type FocusTarget = HTMLElement | string | null | undefined | (() => HTMLElement | null | undefined);

export type FocusContainer = Element | null | undefined | (() => Element | null | undefined);

export type FocusHandoffOptions = {
  /** Element or container that is about to unmount (or triggered the unmount). */
  origin?: Element | null;
  /**
   * Optional container that must remain connected after `tick()` and scopes
   * CSS selector targets. Guards against false triggers during whole-view teardown.
   */
  container?: FocusContainer;
  /** Passed to `HTMLElement.focus({ preventScroll })`. */
  preventScroll?: boolean;
};

export type FocusHandoffActionOptions = {
  /**
   * Container element (or getter) that must remain connected after unmount for
   * focus handoff to run. Defaults to the action node's parent element captured
   * before unmount so route navigation or dialog close will not trigger handoff.
   */
  container?: FocusContainer;
  /**
   * Optional list-item CSS selector (resolved within `container`) or getter for
   * sibling controls. When provided, focus moves to the sibling at
   * `Math.min(index ?? 0, remaining.length - 1)` before falling back to `fallback` / `target`.
   */
  items?: string | (() => Iterable<HTMLElement> | ArrayLike<HTMLElement> | null | undefined);
  /** Index of the unmounting item within `items`. */
  index?: number;
  /** Fallback target or ordered list of fallback targets (element, getter, or CSS selector). */
  target?: FocusTarget | readonly FocusTarget[];
  /** Alias for `target` when used with `items`. */
  fallback?: FocusTarget | readonly FocusTarget[];
  /** Passed to `HTMLElement.focus({ preventScroll })`. */
  preventScroll?: boolean;
  /** Disable handoff dynamically when false (default: true). */
  enabled?: boolean;
};

function resolveContainer(container?: FocusContainer): Element | null {
  const resolved = typeof container === 'function' ? container() : container;
  return resolved instanceof Element ? resolved : null;
}

function resolveTarget(target: FocusTarget, scope?: Element | null): HTMLElement | null {
  if (typeof target === 'string') {
    if (scope) {
      return scope.isConnected ? scope.querySelector<HTMLElement>(target) : null;
    }
    return typeof document !== 'undefined' ? document.querySelector<HTMLElement>(target) : null;
  }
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

function focusFirstAvailable(
  targets: readonly FocusTarget[],
  preventScroll?: boolean,
  scope?: Element | null
): HTMLElement | null {
  for (const candidate of targets) {
    const element = resolveTarget(candidate, scope);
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

  let scope: Element | null = null;
  if (options.container !== undefined) {
    scope = resolveContainer(options.container);
    if (!scope || !scope.isConnected) return null;
  }

  const list = Array.isArray(targets) ? targets : [targets];
  return focusFirstAvailable(list, options.preventScroll, scope);
}

/**
 * Waits for Svelte to flush a list item removal and moves focus to the next
 * remaining control at `Math.min(index, remaining.length - 1)`, or falls back
 * to `fallback` when no enabled sibling controls remain.
 */
export async function focusAfterRemoval(options: {
  index: number;
  getItems: () => Iterable<HTMLElement> | ArrayLike<HTMLElement> | null | undefined;
  fallback?: FocusTarget | readonly FocusTarget[];
  origin?: Element | null;
  container?: FocusContainer;
  preventScroll?: boolean;
}): Promise<HTMLElement | null> {
  if (!canTransferFocus(options.origin)) return null;
  await tick();
  if (!canTransferFocus(options.origin)) return null;

  let scope: Element | null = null;
  if (options.container !== undefined) {
    scope = resolveContainer(options.container);
    if (!scope || !scope.isConnected) return null;
  }

  const rawItems = options.getItems();
  const items = rawItems ? Array.from(rawItems).filter(isFocusable) : [];
  if (items.length > 0) {
    const nextIndex = Math.max(0, Math.min(options.index, items.length - 1));
    return focusElement(items[nextIndex], options.preventScroll);
  }

  if (!options.fallback) return null;
  const fallbacks = Array.isArray(options.fallback) ? options.fallback : [options.fallback];
  return focusFirstAvailable(fallbacks, options.preventScroll, scope);
}

/**
 * Svelte action that transfers focus to a remaining sibling control or fallback
 * target when `node` unmounts, provided focus was inside `node` or fell back to
 * `document.body` and the fallback container remains connected in the DOM.
 */
export function handoffFocusOnUnmount(
  node: HTMLElement,
  options: FocusHandoffActionOptions
): ActionReturn<FocusHandoffActionOptions> {
  let current = options;
  let lastParent: Element | null = node.parentElement;

  return {
    update(nextOptions: FocusHandoffActionOptions) {
      current = nextOptions;
      if (node.parentElement) {
        lastParent = node.parentElement;
      }
    },
    destroy() {
      if (current.enabled === false) return;
      if (!canTransferFocus(node)) return;

      const containerOption = current.container;
      const resolveScope = () => (containerOption !== undefined ? resolveContainer(containerOption) : lastParent);
      const targets = current.fallback ?? current.target;

      if (current.items !== undefined) {
        const itemsOption = current.items;
        void focusAfterRemoval({
          index: current.index ?? 0,
          origin: node,
          container: resolveScope,
          getItems: () => {
            if (typeof itemsOption === 'string') {
              const scope = resolveScope();
              return scope?.isConnected ? scope.querySelectorAll<HTMLElement>(itemsOption) : null;
            }
            return itemsOption();
          },
          fallback: targets,
          preventScroll: current.preventScroll
        });
        return;
      }

      if (!targets) return;
      void restoreFocusAfterUnmount(targets, {
        origin: node,
        container: resolveScope,
        preventScroll: current.preventScroll
      });
    }
  };
}
