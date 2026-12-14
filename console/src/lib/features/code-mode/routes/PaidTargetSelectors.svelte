<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import type { CodeAccount } from '../api.js';
  import { accountStatusBadge, runnerSummary, type PaidTargetOption } from '../presentation.js';
  import { paidProvidersForModel, type PaidTargets } from './routeDraft.js';

  let {
    targets,
    label,
    emptyLabel,
    onchange,
    models,
    providers,
    runners
  }: {
    targets: PaidTargets;
    label: string;
    emptyLabel: string;
    onchange: (targets: PaidTargets) => void;
    models: string[];
    providers: PaidTargetOption[];
    runners: CodeAccount[];
  } = $props();
</script>

{#each models as model (model)}
  {@const target = targets[model]}
  {@const available = paidProvidersForModel(providers, model)}
  {@const provider = available.find((item) => item.id === target?.provider_id)}
  <SelectField
    label={`${label} provider for ${model}`}
    value={target?.provider_id ?? ''}
    onchange={(event) => {
      const provider_id = event.currentTarget.value;
      onchange({ ...targets, [model]: { ...(provider_id ? target : {}), provider_id, slot_id: '' } });
    }}
    placeholder={emptyLabel}
    options={available.map((item) => ({ value: item.id, label: item.name }))}
  >
    {#if target?.provider_id && !provider}
      <option value={target.provider_id}>{target.provider_id} · unavailable</option>
    {/if}
  </SelectField>
  {#if target?.provider_id}
    {@const choices = runners.flatMap((account) =>
      account.runner && account.models.includes(model)
        ? [
            {
              value: account.id,
              label: `${account.name} · ${runnerSummary(account.runner)} · ${accountStatusBadge(account).label}`
            }
          ]
        : []
    )}
    <SelectField
      label={`${label} credential slot for ${model}`}
      value={target.slot_id}
      onchange={(event) => onchange({ ...targets, [model]: { ...target, slot_id: event.currentTarget.value } })}
      required
      placeholder="Choose a credential slot"
      options={(provider?.slots ?? []).map((slot) => ({ value: slot.id, label: slot.name || slot.id }))}
    >
      {#if target.slot_id && !provider?.slots.some((slot) => slot.id === target.slot_id)}
        <option value={target.slot_id}>{target.slot_id} · unavailable</option>
      {/if}
    </SelectField>
    {#if choices.length || target.runner_id}
      <SelectField
        label={`${label} runner for ${model}`}
        value={target.runner_id ?? ''}
        placeholder="Use provider directly"
        options={target.runner_id && !choices.some((choice) => choice.value === target.runner_id)
          ? [...choices, { value: target.runner_id, label: `${target.runner_id} · unavailable` }]
          : choices}
        onchange={(event) => {
          const runner_id = event.currentTarget.value;
          const { provider_id, slot_id } = target;
          onchange({ ...targets, [model]: runner_id ? { provider_id, slot_id, runner_id } : { provider_id, slot_id } });
        }}
      />
    {/if}
  {/if}
{/each}
