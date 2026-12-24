<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { RequestDetail } from '#lib/features/usage/history/api.js';
  import AttemptCard from './AttemptCard.svelte';

  let { data }: { data: RequestDetail } = $props();
</script>

<section class="section" aria-labelledby="attempts-title">
  <div class="section-heading">
    <h2 id="attempts-title">Attempt timeline</h2>
    <StatusBadge label={`${data.attempt_count} ${data.attempt_count === 1 ? 'attempt' : 'attempts'}`} />
  </div>
  {#if data.attempts.length === 0}
    <EmptyState title="No attempts recorded">
      Upstream provider attempts were not recorded for this request or have expired under retention.
    </EmptyState>
  {:else}
    {#if data.attempts.length < data.attempt_count}
      <p class="partial-attempts" role="status">
        Showing {data.attempts.length} of {data.attempt_count} attempts. The rest were not recorded or have been removed by
        retention.
      </p>
    {/if}
    <ol class="timeline">
      {#each data.attempts as attempt (attempt.id)}
        <AttemptCard {attempt} />
      {/each}
    </ol>
  {/if}
</section>

<style>
  .partial-attempts {
    margin-top: 0.75rem;
    color: var(--warning);
    font-size: var(--text-caption);
  }
  .timeline {
    display: grid;
    gap: 0.75rem;
    margin-top: var(--space);
  }
</style>
