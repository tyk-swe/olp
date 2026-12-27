<script lang="ts">
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { getProvider, providerKeys, providerQueries } from '#lib/domain/providers/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { discoverProviderModels } from '../models/models.js';
  import ModelInventoryWorkspace, { type ProviderFilterOption } from './ModelInventoryWorkspace.svelte';

  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
  const canListProviders = $derived(access.allows('GET /api/v1/providers'));

  const providersQuery = createQuery(() => ({ ...providerQueries.all(), enabled: canListProviders }));

  let providerId = $derived(page.url.searchParams.get('provider') ?? '');
  let refreshPickerOpen = $state(false);
  let refreshTargetId = $state('');

  const refreshAction = useAction();
  const capture = usePrincipalLifetime(() => {
    refreshPickerOpen = false;
    refreshTargetId = '';
  });

  const providers = $derived(providersQuery.data ?? []);

  const providerOptions = $derived.by<ProviderFilterOption[]>(() => {
    const items: ProviderFilterOption[] = [{ value: '', label: 'All providers' }];
    for (const provider of providers) {
      items.push({ value: provider.id, label: provider.name });
    }
    if (providerId && !providers.some((provider) => provider.id === providerId)) {
      items.push({ value: providerId, label: 'Selected provider' });
    }
    return items;
  });

  const refreshProviderOptions = $derived<ProviderFilterOption[]>(
    providers.map((provider) => ({ value: provider.id, label: provider.name }))
  );

  function handleProviderChange(nextProviderId: string) {
    providerId = nextProviderId;
    const target = nextProviderId ? `models?provider=${encodeURIComponent(nextProviderId)}` : 'models';
    void goto(resolve(target), { replace: true, reset: false });
  }

  async function refreshProvider(targetProviderId: string): Promise<boolean> {
    if (!canManage || !targetProviderId) return false;
    const current = capture();
    return refreshAction.run(
      async () => {
        const provider = await getProvider(targetProviderId);
        if (!current()) return;
        return discoverProviderModels(provider);
      },
      async (updated) => {
        if (!updated || !current()) return;
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelsOf(targetProviderId) }),
          queryClient.invalidateQueries({ queryKey: overviewKeys.root })
        ]);
        notify(updated.model_count ? 'Models refreshed.' : 'No models found. Add models manually.');
      },
      { key: 'refresh-models', failure: (error) => errorMessage(error, 'Could not refresh provider models.') }
    );
  }

  function handleRefreshClick() {
    if (!canManage) return;
    if (providerId) {
      void refreshProvider(providerId);
      return;
    }
    refreshAction.dismiss();
    refreshTargetId = providers[0]?.id ?? '';
    refreshPickerOpen = true;
  }

  async function submitRefreshPicker(event: SubmitEvent) {
    event.preventDefault();
    if (!refreshTargetId) return;
    const ok = await refreshProvider(refreshTargetId);
    if (ok) {
      refreshPickerOpen = false;
    }
  }
</script>

<ModelInventoryWorkspace
  {providerId}
  {providerOptions}
  onProviderChange={handleProviderChange}
  externalBusy={refreshAction.busy && !refreshPickerOpen}
  externalError={refreshPickerOpen ? '' : refreshAction.error}
>
  {#snippet actions()}
    {#if canManage}
      <a class="button button-secondary" href={resolve('providers/new')}>Add provider</a>
      <Button variant="primary" busy={refreshAction.busy && !refreshPickerOpen} onclick={handleRefreshClick}>
        Refresh models
      </Button>
    {/if}
  {/snippet}
  {#snippet emptyAction()}
    <a class="button button-secondary" href={resolve('providers')}>Open providers</a>
  {/snippet}
</ModelInventoryWorkspace>

{#if refreshPickerOpen}
  <FormDialog
    title="Refresh models"
    description="Choose an existing provider to discover and sync its available models."
    busy={refreshAction.busy}
    dirty={false}
    canClose={() => !refreshAction.busy}
    onClose={() => {
      refreshPickerOpen = false;
      refreshAction.dismiss();
    }}
  >
    <form class="stack" onsubmit={submitRefreshPicker}>
      <FormErrorSummary message={refreshAction.error} />
      {#if refreshProviderOptions.length > 0}
        <SelectField
          label="Provider"
          bind:value={refreshTargetId}
          options={refreshProviderOptions}
          disabled={refreshAction.busy}
          required
        />
        <div class="form-actions">
          <Button
            variant="quiet"
            type="button"
            disabled={refreshAction.busy}
            onclick={() => {
              refreshPickerOpen = false;
              refreshAction.dismiss();
            }}
          >
            Cancel
          </Button>
          <Button variant="primary" type="submit" busy={refreshAction.busy} disabled={!refreshTargetId}>
            Refresh models
          </Button>
        </div>
      {:else}
        <p class="muted">No providers are configured yet. Add a provider first to discover models.</p>
        <div class="form-actions">
          <Button
            variant="quiet"
            type="button"
            onclick={() => {
              refreshPickerOpen = false;
            }}
          >
            Close
          </Button>
          <a class="button button-primary" href={resolve('providers/new')}>Add provider</a>
        </div>
      {/if}
    </form>
  </FormDialog>
{/if}
