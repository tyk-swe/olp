<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import type { CodeRouteWrite } from '#lib/features/code-mode/api.js';
  import type { PaidTargetOption } from '#lib/features/code-mode/presentation.js';

  type PaidTargets = NonNullable<CodeRouteWrite['paid_targets']>;

  let {
    targets,
    label,
    emptyLabel,
    onchange,
    models,
    providers
  }: {
    targets: PaidTargets;
    label: string;
    emptyLabel: string;
    onchange: (targets: PaidTargets) => void;
    models: string[];
    providers: PaidTargetOption[];
  } = $props();
</script>

{#each models as model (model)}
  {@const target = targets[model]}
  <SelectField
    label={`${label} provider for ${model}`}
    value={target?.provider_id ?? ''}
    onchange={(event) => onchange({ ...targets, [model]: { provider_id: event.currentTarget.value, slot_id: '' } })}
    placeholder={emptyLabel}
    options={providers.map((provider) => ({ value: provider.id, label: provider.name }))}
  >
    {#if target?.provider_id && !providers.some((provider) => provider.id === target.provider_id)}
      <option value={target.provider_id}>{target.provider_id} · current selection</option>
    {/if}
  </SelectField>
  {#if target?.provider_id}
    <SelectField
      label={`${label} credential slot for ${model}`}
      value={target.slot_id ?? ''}
      onchange={(event) =>
        onchange({ ...targets, [model]: { provider_id: target.provider_id, slot_id: event.currentTarget.value } })}
      required
      placeholder="Choose a credential slot"
      options={(providers.find((provider) => provider.id === target.provider_id)?.slots ?? []).map((slot) => ({
        value: slot.id,
        label: slot.name || slot.id
      }))}
    />
  {/if}
{/each}
