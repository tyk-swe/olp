<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { getProvider, providerKeys, providerQueries } from '#lib/domain/providers/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { discoverProviderModels } from '../models/models.js';

  let { onClose }: { onClose: () => void } = $props();

  const queryClient = useQueryClient();
  const refreshAction = useAction();
  const capture = usePrincipalLifetime(() => onClose());
  const providersQuery = createQuery(providerQueries.all);

  let selectedProviderId = $state('');

  const providerList = $derived(providersQuery.data ?? []);
  const providerOptions = $derived(providerList.map((provider) => ({ value: provider.id, label: provider.name })));

  $effect(() => {
    if (!selectedProviderId && providerList.length > 0) {
      selectedProviderId = providerList[0].id;
    }
  });

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const providerId = selectedProviderId;
    if (!providerId || refreshAction.busy) return;
    const current = capture();
    await refreshAction.run(
      async () => {
        const provider = await getProvider(providerId);
        if (!current()) return;
        return discoverProviderModels(provider);
      },
      async (updated) => {
        if (!updated || !current()) return;
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelsOf(providerId) }),
          queryClient.invalidateQueries({ queryKey: overviewKeys.root })
        ]);
        if (!current()) return;
        notify(updated.model_count ? 'Models refreshed.' : 'No models found. Add models manually.');
        onClose();
      },
      { key: 'refresh-provider-models', failure: (error) => errorMessage(error, 'Models could not be refreshed.') }
    );
  }
</script>

<FormDialog
  title="Refresh models"
  description="Choose an existing provider to refresh its discovered models."
  busy={refreshAction.busy}
  dirty={false}
  canClose={() => !refreshAction.busy}
  {onClose}
>
  {#snippet children(close)}
    <form class="stack" onsubmit={submit}>
      <FormErrorSummary message={refreshAction.error} focus />
      {#if providersQuery.isPending}
        <Skeleton label="Loading providers…" rows={2} />
      {:else if providersQuery.isError}
        <FormErrorSummary message={errorMessage(providersQuery.error, 'Providers could not be loaded.')} />
      {:else if providerList.length === 0}
        <p class="muted">No providers are configured yet. Add a provider first to discover models.</p>
        <div class="form-actions">
          <Button variant="secondary" onclick={close} busy={false}>Cancel</Button>
          <a class="button button-primary" href={resolve('providers/new')}>Add provider</a>
        </div>
      {:else}
        <SelectField
          label="Provider"
          bind:value={selectedProviderId}
          options={providerOptions}
          disabled={refreshAction.busy}
          data-autofocus
        />
        <div class="form-actions">
          <Button variant="secondary" onclick={close} busy={false} disabled={refreshAction.busy}>Cancel</Button>
          <Button
            type="submit"
            variant="primary"
            busy={refreshAction.busy}
            disabled={!selectedProviderId || refreshAction.busy}
          >
            Refresh models
          </Button>
        </div>
      {/if}
    </form>
  {/snippet}
</FormDialog>
