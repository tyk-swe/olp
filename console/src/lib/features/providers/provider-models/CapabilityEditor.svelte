<script lang="ts">
  import { onMount } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { Provider, ProviderModelInventory } from '#lib/domain/providers/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { stateLabel, stateTitle } from '#lib/format.js';
  import {
    listProviderModelSnapshot,
    modelCapabilityOptions,
    type Capability,
    type ProviderModel
  } from '../models/models';
  import { applyModelChange } from '../models/providerModelActions';
  import { refreshProviderChange } from '../providerChanges';

  let {
    entry,
    onClose,
    onSaved
  }: { entry: ProviderModelInventory; onClose: () => void; onSaved?: () => Promise<void> | void } = $props();
  const client = useQueryClient();
  const action = useAction();
  const intent = useMutationIntent();
  const capture = usePrincipalLifetime(() => onClose());
  let snapshot = $state.raw<{ provider: Provider; model: ProviderModel; options: Capability[] }>();
  let baseline = $state.raw<string[]>([]);
  let selected = $state<string[]>([]);
  const dirty = $derived(
    Boolean(snapshot) &&
      (selected.length !== baseline.length || [...selected].sort().some((id, index) => id !== baseline[index]))
  );
  function key(c: Capability) {
    return [c.operation, c.surface, c.mode].join('/');
  }
  function load() {
    void action.run(
      async () => {
        const [{ provider, items }, choices] = await Promise.all([
          listProviderModelSnapshot(entry.provider_id),
          modelCapabilityOptions(entry.provider_kind)
        ]);
        const model = items.find((item) => item.id === entry.model.id);
        if (!model) throw new Error('This model is no longer available.');
        const options = new Map(
          [...model.capabilities, ...choices].map(({ operation, surface, mode }) => [
            key({ operation, surface, mode }),
            { operation, surface, mode }
          ])
        );
        return { provider, model, options: [...options.values()] };
      },
      (result) => {
        snapshot = result;
        const keys = result.model.capabilities.map(key);
        baseline = [...keys].sort();
        selected = keys;
      },
      { key: 'load' }
    );
  }
  onMount(load);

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
        if (!current()) return;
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
    <FormErrorSummary message={action.error} />
    {#if snapshot}
      <p>
        Choose the operations, client surfaces and modes this model supports. The provider profile is checked on save.
        Existing certifications are retained for unchanged selections.
      </p>
      {#if snapshot.provider.pending_activation || snapshot.provider.state !== 'active'}
        <p>These changes will stay in the provider draft until you activate it.</p>
      {/if}
      <fieldset disabled={action.busy} class="stack">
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
    {:else if action.busy}
      <Skeleton label="Loading capabilities…" rows={4} />
    {/if}
    <div class="form-actions">
      {#if action.error}<Button disabled={action.busy} busy={action.key === 'load'} onclick={load}>Reload</Button>{/if}
      <Button
        variant="primary"
        disabled={!snapshot || !selected.length || action.busy || action.conflict}
        busy={action.key === 'save'}
        onclick={save}
      >
        Save capabilities
      </Button>
    </div>
  </div>
</FormDialog>
