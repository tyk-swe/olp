import { getContext, onDestroy, setContext, type Snippet } from 'svelte';

type SectionHeaderContext = { setActions(actions: Snippet | undefined): void };

const SECTION_HEADER_KEY = Symbol('provider-resources-section-header');

export function provideSectionHeaderActions(setActions: (actions: Snippet | undefined) => void): void {
  setContext<SectionHeaderContext>(SECTION_HEADER_KEY, { setActions });
}

/**
 * Registers header action buttons with the enclosing SectionLayout.
 * Returns true when an enclosing layout accepted the actions, or false when
 * mounted standalone (e.g. in isolated component tests).
 */
export function useSectionHeaderActions(actions: Snippet): boolean {
  const context = getContext<SectionHeaderContext | undefined>(SECTION_HEADER_KEY);
  if (!context) return false;
  context.setActions(actions);
  onDestroy(() => {
    context.setActions(undefined);
  });
  return true;
}
