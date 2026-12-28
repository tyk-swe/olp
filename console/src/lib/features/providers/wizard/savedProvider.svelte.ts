import { SvelteSet } from 'svelte/reactivity';
import { useQueryClient } from '@tanstack/svelte-query';
import { providerKeys, type Provider } from '#lib/domain/providers/api.js';
import { listProviderModelSnapshot } from '../models/models';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';

export type SavedProvider = ReturnType<typeof useSavedProvider>;

export function useSavedProvider() {
  const client = useQueryClient();
  let id = $state('');
  let snapshot = $state.raw<Awaited<ReturnType<typeof listProviderModelSnapshot>>>();
  const capture = usePrincipalLifetime(() => {
    id = '';
    snapshot = undefined;
  });
  return {
    get id() {
      return id;
    },
    get provider() {
      return snapshot?.provider ?? null;
    },
    get items() {
      return snapshot?.items ?? [];
    },
    adopt(providerId: string) {
      id = providerId;
    },
    record(provider: Provider, modelIds: readonly string[], enabled: boolean) {
      if (!snapshot) return;
      const changed = new SvelteSet(modelIds);
      snapshot = {
        provider,
        items: snapshot.items.map((model) => (changed.has(model.id) ? { ...model, enabled } : model))
      };
    },
    async refetch() {
      const current = capture();
      const providerId = id;
      const result = await client.fetchQuery({
        queryKey: providerKeys.snapshot(providerId),
        queryFn: ({ signal }) => listProviderModelSnapshot(providerId, signal),
        staleTime: 0
      });
      if (current()) snapshot = result;
      return result;
    }
  };
}
