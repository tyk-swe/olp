<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import { SECTION_COPY } from '#lib/copy/glossary.js';
  import { formatBudget, formatCompact, formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import { budgetStateNote, budgetWindowState } from '#lib/features/access/api-keys/budgetPresentation.js';
  import BudgetStatus from '#lib/features/budgets/BudgetStatus.svelte';
  import { currentBudgetLimit, rolloverText } from '#lib/features/budgets/budgetLimit.js';
  import { presentUsageCompleteness } from './completenessPresentation.js';
  import type { getApiKey } from '#lib/domain/api-keys/api.js';
  import type { UsageSummary } from '#lib/domain/usage/api.js';
  import type { UsageCompleteness } from '#lib/features/usage/usage.js';

  let {
    apiKey,
    completeness,
    summary
  }: {
    apiKey: Pick<Awaited<ReturnType<typeof getApiKey>>, 'id' | 'name' | 'budget'> | null;
    completeness: UsageCompleteness;
    summary: Pick<UsageSummary, 'currency'>;
  } = $props();

  const budgetWindows = ['daily', 'weekly', 'monthly', 'total'] as const;
</script>

{#if apiKey}
  {@const budget = apiKey.budget}
  {@const currency = summary.currency}
  <section class="card budget-line stack" aria-label="Filtered API key budget">
    <div class="budget-key">
      <p>API key budget</p>
      <strong>{apiKey.name}</strong>
      <span class="mono">{apiKey.id}</span>
      {#if budget.enforcement_state}<BudgetStatus report={budget} />{/if}
    </div>
    {#each budgetWindows as name (name)}
      {@const window = budget[name]}
      {#if window}
        {@const limit = currentBudgetLimit(window)}
        {@const state = budgetWindowState(budget, name)}
        {@const note = budgetStateNote(state)}
        {@const adjustment = rolloverText(window.rollover_adjustment, currency)}
        <div>
          <p>{name === 'total' && !window.budget_duration ? 'Lifetime' : stateTitle(name)} accrued / limit</p>
          <strong class:danger-text={state === 'exhausted'}>
            {formatBudget(window.accrued, currency)} / {limit === null ? 'No limit' : formatBudget(limit, currency)}
          </strong>
          {#if name !== 'total' || window.budget_duration}<span>
              Window ends {formatDate(window.window_ends_at)}
            </span>{/if}
          {#if adjustment}<span>{adjustment}</span>{/if}
          {#if note}<span class:danger-text={state === 'exhausted'}>
              {note}
            </span>{/if}
        </div>
      {/if}
    {/each}
    <div>
      <p>Unpriced attempts this budget month</p>
      <strong class:unpriced={budget.unpriced_attempts > 0}>
        {formatInteger(budget.unpriced_attempts)}
      </strong>
      <span>Unpriced attempts accrue 0.</span>
    </div>
  </section>
{/if}

<Advanced label="Data pipeline details" open={presentUsageCompleteness(completeness).kind !== 'complete'}>
  <section class="metric-grid pipeline-grid" aria-label="Request metadata persistence and usage range coverage">
    <article class="card metric-card">
      <p>Request metadata consumer</p>
      <strong class:danger-text={completeness.request_metadata_consumer.state === 'stale'}>
        {stateTitle(completeness.request_metadata_consumer.state)}
      </strong>
      <span>
        {!completeness.request_metadata_consumer.checked_at
          ? 'No worker checkpoint recorded'
          : completeness.request_metadata_consumer.heartbeat_age_seconds == null
            ? 'Checkpoint age unknown'
            : `Checkpoint ${completeness.request_metadata_consumer.heartbeat_age_seconds}s ago`}
      </span>
    </article>
    <article class="card metric-card">
      <p>Pending acknowledgements</p>
      <strong>
        {formatCompact(completeness.request_metadata_consumer.pending_events)}
      </strong>
      <span>
        {completeness.request_metadata_consumer.oldest_pending_at
          ? 'Oldest pending event is tracked'
          : 'No delivered events waiting'}
      </span>
    </article>
    <article class="card metric-card">
      <p>Stream lag</p>
      <strong>
        {formatCompact(completeness.request_metadata_consumer.lag_events)}
      </strong>
      <span>Events not yet delivered to the worker</span>
    </article>
    <article class="card metric-card">
      <p>Range coverage</p>
      <strong class:danger-text={completeness.coverage.approximate}>
        {completeness.coverage.range_complete ? 'Exact' : 'Incomplete'}
      </strong>
      <span>
        {completeness.coverage.approximate ? 'Approximate totals · ' : ''}{completeness.coverage
          .excluded_partial_aggregate_boundaries} partial retained-hour {completeness.coverage
          .excluded_partial_aggregate_boundaries === 1
          ? 'boundary'
          : 'boundaries'} excluded
      </span>
    </article>
    <article class="card metric-card">
      <p>Priced requests</p>
      <strong>{formatCompact(completeness.priced_count)}</strong>
      <span>
        of {formatCompact(completeness.request_count)} requests in range
      </span>
    </article>
    <article class="card metric-card">
      <p>{SECTION_COPY.gatewayRestarts.uncertainRestartsLabel}</p>
      <strong class:danger-text={completeness.uncertain_request_metadata_gap_count > 0}>
        {formatCompact(completeness.uncertain_request_metadata_gap_count)}
      </strong>
      <span>{SECTION_COPY.gatewayRestarts.uncertainRestartsDescription}</span>
    </article>
  </section>
</Advanced>

<style>
  .budget-line {
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 12rem), 1fr));
    margin-top: 1rem;
    padding: var(--pad-card);
  }
  .budget-line > div {
    display: grid;
    align-content: start;
    gap: 0.2rem;
  }
  .budget-line p,
  .budget-line span {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .budget-line strong {
    font-variant-numeric: tabular-nums;
    font-weight: 600;
  }
  .budget-key .mono {
    overflow-wrap: anywhere;
  }
  .budget-line .danger-text {
    color: var(--danger);
  }
  .metric-card span {
    display: block;
    margin-top: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .danger-text {
    color: var(--danger);
  }
  @media (min-width: 64.0625rem) {
    .metric-grid.pipeline-grid {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
  }
</style>
