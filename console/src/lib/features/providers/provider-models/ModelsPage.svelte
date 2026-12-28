<script lang="ts">
  import { untrack } from 'svelte';
  import { SvelteURLSearchParams } from 'svelte/reactivity';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import Button from '#lib/components/Button.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { getProvider, providerKeys, providerQueries } from '#lib/domain/providers/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { discoverProviderModels } from '../models/models.js';
  import ModelInventoryWorkspace from './ModelInventoryWorkspace.svelte';
  import RefreshProviderModelsDialog from './RefreshProviderModelsDialog.svelte';

  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
  const canReadProviders = $derived(access.allows('GET /api/v1/providers'));

  const providersQuery = createQuery(() => ({ ...providerQueries.all(), enabled: canReadProviders }));

  const urlProvider = $derived(page.url.searchParams.get('provider')?.trim() ?? '');
  let providerId = $state(page.url.searchParams.get('provider')?.trim() ?? '');
  let refreshDialogOpen = $state(false);

  const capture = usePrincipalLifetime(() => {
    refreshDialogOpen = false;
  });
  const refreshAction = useAction();

  $effect(() => {
    const nextFromUrl = urlProvider;
    untrack(() => {
      if (providerId !== nextFromUrl) {
        providerId = nextFromUrl;
      }
    });
  });

  const providerOptions = $derived.by(() => {
    const options = (providersQuery.data ?? []).map((provider) => ({ value: provider.id, label: provider.name }));
    if (providerId && !options.some((option) => option.value === providerId)) {
      options.unshift({ value: providerId, label: providerId });
    }
    return options;
  });

  function syncProviderUrl(nextProviderId: string) {
    const params = new SvelteURLSearchParams([...page.url.searchParams]);
    if (nextProviderId) params.set('provider', nextProviderId);
    else params.delete('provider');
    const query = params.toString();
    void goto(query ? resolve(`models?${query}`) : resolve('models'), { replace: true, reset: false });
  }

  function onProviderChange() {
    syncProviderUrl(providerId);
  }

  function clearProviderFilter() {
    if (!providerId) return;
    providerId = '';
    syncProviderUrl('');
  }

  async function refreshModels() {
    if (!canManage || refreshAction.busy) return;
    if (!providerId) {
      refreshDialogOpen = true;
      return;
    }
    const targetId = providerId;
    const current = capture();
    await refreshAction.run(
      async () => {
        const provider = await getProvider(targetId);
        if (!current()) return;
        return discoverProviderModels(provider);
      },
      async (updated) => {
        if (!updated || !current()) return;
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelsOf(targetId) }),
          queryClient.invalidateQueries({ queryKey: overviewKeys.root })
        ]);
        if (!current()) return;
        notify(updated.model_count ? 'Models refreshed.' : 'No models found. Add models manually.');
      },
      { key: 'refresh-models', failure: (error) => errorMessage(error, 'Models could not be refreshed.') }
    );
  }
</script>

<ModelInventoryWorkspace
  providerFilter={providerId}
  externalError={refreshAction.error}
  externalBusy={refreshAction.busy}
  onClearExtraFilters={clearProviderFilter}
>
  {#snippet providerFilterControl()}
    <SelectField
      label="Provider"
      bind:value={providerId}
      onchange={onProviderChange}
      placeholder="All providers"
      options={providerOptions}
    />
  {/snippet}

  {#snippet actions()}
    {#if canManage}
      <a class="button button-secondary" href={resolve('providers/new')}>Add provider</a>
      <Button variant="primary" busy={refreshAction.busy} disabled={refreshAction.busy} onclick={refreshModels}>
        Refresh models
      </Button>
    {/if}
  {/snippet}
</ModelInventoryWorkspace>

{#if refreshDialogOpen}
  <RefreshProviderModelsDialog onClose={() => (refreshDialogOpen = false)} />
{/if}
