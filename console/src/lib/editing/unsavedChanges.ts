import { beforeNavigate, goto } from '$app/navigation';
import { replaceEqualDeep } from '@tanstack/svelte-query';
import { requestDiscardConfirmation } from './unsavedChangesPrompt.svelte.js';

let pendingNavigation: unknown = null;
let bypassHref: string | null = null;
let allowedNavigation: unknown = null;

export function hasChanges<Draft>(saved: Draft, edited: Draft): boolean {
  return replaceEqualDeep(saved, edited) !== saved;
}

/** Local transitions must ask before replacing the same draft that route
 * navigation protects. */
export async function confirmDiscardChanges(isDirty: boolean): Promise<boolean> {
  if (!isDirty) return true;
  return requestDiscardConfirmation();
}

export function guardUnsavedChanges(
  isDirty: () => boolean,
  options?: {
    readonly includeSearch?: boolean;
    readonly title?: string;
    readonly body?: string;
    readonly confirmLabel?: string;
  }
) {
  beforeNavigate((navigation) => {
    if (allowedNavigation === navigation) return;
    if (bypassHref !== null && navigation.to?.url.href === bypassHref) {
      bypassHref = null;
      allowedNavigation = navigation;
      return;
    }
    if (navigation.shallow && navigation.type === 'goto') return;
    if (
      navigation.type !== 'leave' &&
      navigation.from?.url.pathname === navigation.to?.url.pathname &&
      (!options?.includeSearch || navigation.from?.url.search === navigation.to?.url.search)
    ) {
      return;
    }
    if (!isDirty()) return;

    navigation.cancel();

    if (navigation.type === 'leave') return;
    if (pendingNavigation === navigation) return;
    pendingNavigation = navigation;

    const target = navigation.to?.url;
    void requestDiscardConfirmation({
      title: options?.title ?? 'Discard unsaved changes?',
      body: options?.body ?? 'You have unsaved edits on this page. Leave without saving?',
      confirmLabel: options?.confirmLabel ?? 'Discard and leave'
    }).then((confirmed) => {
      if (pendingNavigation === navigation) pendingNavigation = null;
      if (!confirmed || !target) return;
      bypassHref = target.href;
      // eslint-disable-next-line svelte/no-navigation-without-resolve
      void goto(target).finally(() => {
        if (bypassHref === target.href) bypassHref = null;
      });
    });
  });
}
