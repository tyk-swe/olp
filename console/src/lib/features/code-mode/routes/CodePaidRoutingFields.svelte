<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import PaidTargetSelectors from './PaidTargetSelectors.svelte';
  import type { CodeAccount } from '#lib/features/code-mode/api.js';
  import type { PaidTargetOption } from '#lib/features/code-mode/presentation.js';

  import type { PaidTargets } from './routeDraft.js';

  let {
    paidParticipation = $bindable(),
    paidTargets = $bindable(),
    paidFallbackTargets = $bindable(),
    models,
    providers,
    runners,
    recoveryAttempts = 0,
    error
  }: {
    paidParticipation: boolean;
    paidTargets: PaidTargets;
    paidFallbackTargets: PaidTargets;
    models: string[];
    providers: PaidTargetOption[];
    runners: CodeAccount[];
    recoveryAttempts?: number;
    error?: string;
  } = $props();

  const id = $props.id();
  const errorId = `${id}-paid-targets-error`;
  const hasFallbackSelected = $derived(models.some((model) => !!paidFallbackTargets[model]?.provider_id));
</script>

<div class="form-field">
  <CheckField
    id="code-paid-participation"
    label="Permit paid API targets"
    bind:checked={paidParticipation}
    aria-invalid={error ? 'true' : undefined}
    aria-describedby={error ? errorId : undefined}
  />
</div>
<FieldError id={errorId} message={error} />
{#if paidParticipation}
  {#each runners as runner (runner.id)}
    <small>{runner.name} · {runner.models.join(', ')}</small>
  {/each}
  {#if !models.length}
    <p class="section-help">Add at least one model above before assigning paid API targets.</p>
  {:else}
    {#if !providers.some((provider) => provider.slots.length)}
      <p class="section-help">No active metered API providers with enabled credentials exist in this project yet.</p>
    {/if}
    <PaidTargetSelectors
      targets={paidTargets}
      label="Direct paid API"
      emptyLabel="Use subscription pool"
      onchange={(targets) => (paidTargets = targets)}
      {models}
      {providers}
      {runners}
    />
    <PaidTargetSelectors
      targets={paidFallbackTargets}
      label="Paid fallback"
      emptyLabel="No paid fallback"
      onchange={(targets) => (paidFallbackTargets = targets)}
      {models}
      {providers}
      {runners}
    />
    {#if hasFallbackSelected && recoveryAttempts < 1}
      <Callout tone="warning">Saving a paid fallback enables one automatic recovery attempt.</Callout>
    {/if}
  {/if}
{/if}
