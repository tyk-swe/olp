<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { providerQueries } from '#lib/domain/providers/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { refreshProviderModels } from './refreshProviderModels.js';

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
    await refreshProviderModels({
      action: refreshAction,
      queryClient,
      providerId,
      isCurrent: current,
      key: 'refresh-provider-models',
      onSuccess: onClose
    });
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
        <div class="form-actions">
          <Button variant="secondary" onclick={close} busy={false}>Cancel</Button>
          <Button
            busy={providersQuery.isFetching}
            disabled={providersQuery.isFetching}
            onclick={() => void providersQuery.refetch()}
          >
            Reload
          </Button>
        </div>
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
