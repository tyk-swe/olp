<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { providerKeys, type ProviderModelInventory } from '#lib/domain/providers/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { stateLabel, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { providerModelQueries, type Capability, type ProviderModel } from '../models/models';
  import { applyModelChange } from '../models/providerModelActions';
  import { refreshProviderChange } from '../providerChanges';

  let {
    entry,
    onClose,
    onSaved
  }: { entry: ProviderModelInventory; onClose: () => void; onSaved?: () => void | Promise<void> } = $props();
  const client = useQueryClient();
  const action = useAction();
  const intent = useMutationIntent();
  const capture = usePrincipalLifetime(() => onClose());

  const snapshotQuery = createQuery(() => ({
    ...providerModelQueries.snapshot(entry.provider_id),
    notifyOnChangeProps: 'all'
  }));
  const optionsQuery = createQuery(() => ({
    ...providerModelQueries.capabilityOptions(entry.provider_kind),
    notifyOnChangeProps: 'all'
  }));

  let initializedFor = $state<string | null>(null);
  let syncedModel = $state.raw<ProviderModel | null>(null);
  let reloading = $state(false);
  let baseline = $state.raw<string[]>([]);
  let selected = $state<string[]>([]);

  function key(c: Capability) {
    return [c.operation, c.surface, c.mode].join('/');
  }

  const entryKey = $derived(`${entry.provider_id}:${entry.model.id}`);
  const resolvedModel = $derived(snapshotQuery.data?.items.find((item) => item.id === entry.model.id));
  const missingModel = $derived(Boolean(snapshotQuery.data) && !resolvedModel);
  const snapshot = $derived.by(() => {
    if (!snapshotQuery.data || !optionsQuery.data || !resolvedModel) return undefined;
    const options = Object.values(
      Object.fromEntries(
        [...resolvedModel.capabilities, ...optionsQuery.data].map(({ operation, surface, mode }) => [
          key({ operation, surface, mode }),
          { operation, surface, mode }
        ])
      )
    );
    return { provider: snapshotQuery.data.provider, model: resolvedModel, options };
  });

  const loading = $derived(snapshotQuery.isPending || optionsQuery.isPending || reloading);
  const loadError = $derived(
    snapshotQuery.isError
      ? errorMessage(snapshotQuery.error)
      : optionsQuery.isError
        ? errorMessage(optionsQuery.error)
        : missingModel
          ? 'This model is no longer available.'
          : ''
  );
  const error = $derived(action.error || loadError);

  const dirty = $derived(
    Boolean(snapshot) &&
      initializedFor === entryKey &&
      (selected.length !== baseline.length || [...selected].sort().some((id, index) => id !== baseline[index]))
  );

  function syncSelection(model: ProviderModel, targetKey: string) {
    const keys = model.capabilities.map(key);
    baseline = [...keys].sort();
    selected = keys;
    initializedFor = targetKey;
    syncedModel = model;
  }

  $effect(() => {
    if (!snapshot) return;
    if (initializedFor !== entryKey || (!dirty && syncedModel !== snapshot.model)) {
      syncSelection(snapshot.model, entryKey);
    }
  });

  async function reload() {
    if (reloading || action.busy) return;
    action.reset();
    reloading = true;
    const current = capture();
    const targetKey = entryKey;
    try {
      const [snapshotResult, optionsResult] = await Promise.all([snapshotQuery.refetch(), optionsQuery.refetch()]);
      if (!current()) return;
      if (snapshotResult.data && optionsResult.data) {
        const model = snapshotResult.data.items.find((item) => item.id === entry.model.id);
        if (model) {
          syncSelection(model, targetKey);
        }
      }
    } finally {
      if (current()) reloading = false;
    }
  }

  function save() {
    if (!snapshot) return;
    const { provider, model, options } = snapshot;
    const capabilities = options.filter((item) => selected.includes(key(item)));
    const current = capture();
    void action.run(
      () => applyModelChange(provider, model.id, model.enabled, intent, current, capabilities),
      async (receipt) => {
        if (!receipt) return;
        const refreshed = await refreshProviderChange(client, receipt.change);
        await client.invalidateQueries({ queryKey: providerKeys.snapshot(provider.id) });
        await onSaved?.();
        if (!current()) return;
        baseline = [...selected].sort();
        notify(refreshed.kind === 'refreshed' ? receipt.notice : refreshed.message);
        onClose();
      },
      { key: 'save' }
    );
  }
</script>

<FormDialog
  title="Edit capabilities"
  description={entry.model.upstream_model}
  busy={action.busy}
  {dirty}
  canClose={() => !action.busy}
  {onClose}
>
  <div class="stack">
    <FormErrorSummary message={error} />
    {#if snapshot}
      <p>
        Choose the operations, client surfaces and modes this model supports. The provider profile is checked on save.
        Existing certifications are retained for unchanged selections.
      </p>
      {#if snapshot.provider.pending_activation || snapshot.provider.state !== 'active'}
        <p>These changes will stay in the provider draft until you activate it.</p>
      {/if}
      <fieldset disabled={action.busy || reloading} class="stack">
        <legend>{selected.length} of 64 capabilities selected</legend>
        {#each snapshot.options as option (key(option))}
          <CheckField
            checked={selected.includes(key(option))}
            disabled={selected.length >= 64 && !selected.includes(key(option))}
            onchange={(event) =>
              (selected = event.currentTarget.checked
                ? [...selected, key(option)]
                : selected.filter((id) => id !== key(option)))}
            label={`${stateTitle(option.operation)} · ${stateLabel(option.surface)} · ${stateLabel(option.mode)}`}
          />
        {/each}
      </fieldset>
    {:else if loading}
      <Skeleton label="Loading capabilities…" rows={4} />
    {/if}
    <div class="form-actions">
      {#if error}<Button disabled={action.busy || reloading} busy={reloading} onclick={reload}>Reload</Button>{/if}
      <Button
        variant="primary"
        disabled={!snapshot || !selected.length || action.busy || reloading || action.conflict}
        busy={action.key === 'save'}
        onclick={save}
      >
        Save capabilities
      </Button>
    </div>
  </div>
</FormDialog>
