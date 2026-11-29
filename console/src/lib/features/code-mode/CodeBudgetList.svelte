<script lang="ts">
  import ResourceCard from './ResourceCard.svelte';
  import { tokenCount } from './presentation';
  import type { CodeBudget } from '#lib/features/code-mode/api.js';

  let {
    items,
    allowed,
    busy,
    onEdit
  }: {
    items: CodeBudget[];
    allowed: boolean;
    busy: boolean;
    onEdit: (budget: CodeBudget) => void;
  } = $props();
</script>

<p class="section-help">
  Daily and monthly caps count tokens in UTC periods, not subscription allowance
  or billed spend. Key request, rate and concurrency limits still apply, and
  paid API targets also need known pricing and monetary admission.
</p>
{#each items as budget (budget.id)}
  {#snippet actions()}
    <button
      class="button button-secondary button-sm"
      type="button"
      disabled={busy}
      onclick={() => onEdit(budget)}
    >
      Edit budget
    </button>
  {/snippet}
  <ResourceCard title="Token budget" actions={allowed ? actions : undefined}>
    <dl class="detail-list">
      <dt>Budget</dt>
      <dd>{budget.id} · {budget.enabled ? 'Enabled' : 'Disabled'}</dd>
      <dt>Route / key scope</dt>
      <dd>
        {budget.route_id ?? 'All project routes'} / {budget.api_key_id ??
          'All project keys'}
      </dd>
      <dt>Daily tokens</dt>
      <dd>
        {budget.daily_tokens == null
          ? 'No cap'
          : tokenCount(budget.daily_tokens)}
      </dd>
      <dt>Monthly tokens</dt>
      <dd>
        {budget.monthly_tokens == null
          ? 'No cap'
          : tokenCount(budget.monthly_tokens)}
      </dd>
    </dl>
  </ResourceCard>
{/each}
