<script lang="ts">
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import type { UsageCompleteness } from '#lib/features/usage/usage.js';
  import { presentUsageCompleteness } from '#lib/features/usage/completenessPresentation.js';

  let { completeness }: { completeness: UsageCompleteness } = $props();
  const presentation = $derived(presentUsageCompleteness(completeness));
</script>

<div
  class="completeness"
  role={presentation.kind === 'warning' && !presentation.danger
    ? 'status'
    : undefined}
>
  {#if presentation.kind === 'warning'}
    <Callout
      tone={presentation.danger ? 'danger' : 'warning'}
      title={presentation.title}
    >
      {presentation.detail}
      {#snippet actions()}
        <a class="button button-secondary button-sm" href={resolve('health')}>
          Open health
        </a>
      {/snippet}
    </Callout>
  {:else}
    <p class="complete">
      <NavIcon name="check" size={16} />
      Usage accounting and pricing are complete for this range.
    </p>
  {/if}
</div>

<style>
  .completeness {
    margin-block: 1.25rem 1rem;
  }
  .complete {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    color: var(--success);
    font-size: var(--text-body-sm);
  }
</style>
