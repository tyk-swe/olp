<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import PaidTargetSelectors from './PaidTargetSelectors.svelte';
  import type { CodeRouteWrite } from '#lib/features/code-mode/api.js';
  import type { PaidTargetOption } from './presentation';

  type PaidTargets = NonNullable<CodeRouteWrite['paid_targets']>;

  let {
    paidParticipation = $bindable(),
    paidTargets = $bindable(),
    paidFallbackTargets = $bindable(),
    models,
    providers,
    recoveryAttempts = 0,
    error
  }: {
    paidParticipation: boolean;
    paidTargets: PaidTargets;
    paidFallbackTargets: PaidTargets;
    models: string[];
    providers: PaidTargetOption[];
    recoveryAttempts?: number;
    error?: string;
  } = $props();

  const hasFallbackSelected = $derived(
    models.some((model) => !!paidFallbackTargets[model]?.provider_id)
  );
</script>

<div class="form-field">
  <label class="check-field">
    <input
      id="code-paid-participation"
      type="checkbox"
      bind:checked={paidParticipation}
    />Permit paid API targets
  </label>
  <small>
    Route specific models directly to a metered API provider, or use one as a
    fallback when subscriptions cannot serve. Requires pricing and spend limits.
  </small>
</div>
{#if error}<p class="field-error">{error}</p>{/if}
{#if paidParticipation}
  {#if !models.length}
    <p class="section-help">
      Add at least one model above before assigning paid API targets.
    </p>
  {:else if !providers.length}
    <p class="section-help">
      No active metered API providers with enabled credentials exist in this
      project yet.
    </p>
  {:else}
    <PaidTargetSelectors
      targets={paidTargets}
      prefix="paid"
      label="Direct paid API"
      emptyLabel="Use subscription pool"
      onchange={(targets) => (paidTargets = targets)}
      {models}
      {providers}
    />
    <PaidTargetSelectors
      targets={paidFallbackTargets}
      prefix="fallback"
      label="Paid fallback"
      emptyLabel="No paid fallback"
      onchange={(targets) => (paidFallbackTargets = targets)}
      {models}
      {providers}
    />
    {#if hasFallbackSelected && recoveryAttempts < 1}
      <Callout tone="warning">
        Set Automatic recovery attempts to 1 or 2 under Aliases & recovery so
        paid fallback can activate.
      </Callout>
    {/if}
  {/if}
{/if}
