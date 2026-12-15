import { SvelteSet } from 'svelte/reactivity';
import { useQueryClient } from '@tanstack/svelte-query';
import { readResult } from '#lib/editing/result.js';
import { errorMessage } from '#lib/management/http.js';
import { declareProviderModels, discoverProviderModels } from '../models/models';
import { validateModelNames } from '../providerEditor';
import { refreshProviderChange } from '../providerChanges';
import type { WizardOperation } from './operation.svelte';
import type { SavedProvider } from './savedProvider.svelte';

export function useWizardModels(operation: WizardOperation, saved: SavedProvider, showModels: () => void) {
  const client = useQueryClient();
  let manualNames = $state('');
  let hint = $state('');
  let needsRefresh = $state(false);
  let selection = $state.raw<ReadonlySet<string>>(new SvelteSet());

  async function refresh(isCurrent: () => boolean, added: readonly string[] = []) {
    const result = await readResult(saved.refetch);
    if (!isCurrent()) return;
    needsRefresh = !result.ok;
    if (!result.ok) return operation.reportRefreshFailure(errorMessage(result.error));
    selection = new SvelteSet(
      saved.items.filter((item) => selection.has(item.id) || added.includes(item.upstream_model)).map((item) => item.id)
    );
    await refreshProviderChange(client, { kind: 'connection' });
  }

  return {
    get manualNames() {
      return manualNames;
    },
    set manualNames(value: string) {
      manualNames = value;
    },
    get hint() {
      return hint;
    },
    get needsRefresh() {
      return needsRefresh;
    },
    get selection() {
      return selection;
    },
    select(ids: readonly string[], enabled: boolean) {
      const changed = new SvelteSet(ids);
      selection = enabled
        ? new SvelteSet([...selection, ...ids])
        : new SvelteSet([...selection].filter((id) => !changed.has(id)));
    },
    async start(manual: boolean, seed: string, isCurrent: () => boolean) {
      const provider = saved.provider;
      if (!provider) return;
      hint = '';
      manualNames = '';
      const missing = Boolean(seed && !saved.items.some((item) => item.upstream_model === seed));
      selection = new SvelteSet(
        saved.items.filter((item) => (seed ? item.upstream_model === seed : item.enabled)).map((item) => item.id)
      );
      const updated = missing ? await declareProviderModels(provider, [seed]) : provider;
      if (!isCurrent()) return;
      if (!manual) {
        const result = await readResult(() => discoverProviderModels(updated));
        if (!isCurrent()) return;
        if (!result.ok) hint = `Discovery failed. ${errorMessage(result.error)} Enter model IDs below.`;
        else if (!result.value.model_count) hint = 'No models found. Enter model IDs below.';
      }
      if (!manual || missing) await refresh(isCurrent, [seed]);
      if (isCurrent()) showModels();
    },
    retry: () => operation.run('refresh', (isCurrent) => refresh(isCurrent)),
    async declare() {
      const provider = saved.provider;
      if (!provider || needsRefresh) return;
      const names = validateModelNames(manualNames);
      if (!operation.check(names)) return;
      await operation.run(
        'declare-models',
        async (isCurrent) => {
          await declareProviderModels(provider, names.value);
          if (!isCurrent()) return;
          manualNames = '';
          hint = '';
          await refresh(isCurrent, names.value);
        },
        { serverFields: { models: 'manualModelNames' } }
      );
    }
  };
}
