import { SvelteMap } from 'svelte/reactivity';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
import type { CapabilityDeclaration } from './models.js';

type CapabilityDraft = {
  enabled: boolean;
  capabilities: CapabilityDeclaration[];
  providerEtag: string;
  signature: string;
};

export type CapabilityDrafts = ReturnType<typeof useCapabilityDrafts>;

export function useCapabilityDrafts() {
  const drafts = new SvelteMap<string, CapabilityDraft>();
  usePrincipalLifetime(() => drafts.clear());
  guardUnsavedChanges(() => drafts.size > 0);
  return drafts;
}
