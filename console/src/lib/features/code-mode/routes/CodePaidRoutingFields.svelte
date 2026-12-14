<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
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

  const hasFallbackSelected = $derived(models.some((model) => !!paidFallbackTargets[model]?.provider_id));
</script>

<div class="form-field">
  <CheckField id="code-paid-participation" label="Permit paid API targets" bind:checked={paidParticipation} />
  <small>
    Route specific models directly to a metered API provider, or use one as a fallback when subscriptions cannot serve.
    Requires pricing and spend limits.
  </small>
</div>
{#if error}<p class="field-error">{error}</p>{/if}
{#if paidParticipation}
  {#if runners.length}
    <p class="section-help">
      A metered runner uses its own sign-in. Choose a matching published provider and credential slot to set the price
      and limits. Add the model ID above, then select the runner for direct use or fallback.
    </p>
    {#each runners as runner (runner.id)}
      <small>{runner.name} · {runner.models.join(', ')}</small>
    {/each}
  {/if}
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
      <Callout tone="warning">
        Set Automatic recovery attempts to 1 or 2 under Aliases & recovery so paid fallback can activate.
      </Callout>
    {/if}
  {/if}
{/if}
