<script lang="ts">
  import PaidTargetSelectors from './PaidTargetSelectors.svelte';
  import type { CodeRouteWrite } from '#lib/features/code-mode/api.js';
  import type { PaidTargetOption } from './presentation';

  type PaidTargets = NonNullable<CodeRouteWrite['paid_targets']>;

  let {
    paidParticipation = $bindable(),
    paidTargets = $bindable(),
    paidFallbackTargets = $bindable(),
    models,
    providers
  }: {
    paidParticipation: boolean;
    paidTargets: PaidTargets;
    paidFallbackTargets: PaidTargets;
    models: string[];
    providers: PaidTargetOption[];
  } = $props();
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
    Mapped models go straight to the metered target even if a subscription
    supports them, while fallback targets try subscriptions first. Each paid
    attempt needs known pricing and every applicable spend limit.
  </small>
</div>
{#if paidParticipation}
  <PaidTargetSelectors
    targets={paidTargets}
    prefix="paid"
    label="Paid API"
    emptyLabel="Use the subscription pool"
    onchange={(targets) => (paidTargets = targets)}
    {models}
    {providers}
  />
  <p class="section-help">
    Paid fallback needs bounded recovery, proven nonexecution and complete
    portable input, and prefers the exact model. A different model also needs
    model rewriting and an explicit model pool.
  </p>
  <PaidTargetSelectors
    targets={paidFallbackTargets}
    prefix="fallback"
    label="Paid fallback"
    emptyLabel="No paid fallback"
    onchange={(targets) => (paidFallbackTargets = targets)}
    {models}
    {providers}
  />
  <p class="section-help">
    Paid targets use their native HTTP protocol. Publish after changing a
    provider or slot. Targets with request defaults, caller credentials or
    subscription adapters are unsupported.
  </p>
{/if}
