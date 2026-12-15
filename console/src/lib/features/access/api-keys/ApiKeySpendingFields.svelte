<script lang="ts">
  import { currentBudgetLimit } from '#lib/features/budgets/budgetLimit.js';
  import { budgetStateNote, budgetWindowState, type ApiKeyBudget, type BudgetState } from './budgetPresentation.js';
  import { formatBudget, formatDate, formatInteger } from '#lib/format.js';

  let { budget }: { budget: ApiKeyBudget } = $props();
</script>

{#snippet budgetWindow(label: string, window: ApiKeyBudget['daily'], state: BudgetState)}
  {@const note = budgetStateNote(state)}
  {@const limit = currentBudgetLimit(window)}
  <div>
    <span>{label} accrued / limit</span>
    <strong class:danger-text={state === 'exhausted'}>
      {formatBudget(window.accrued)} / {limit === null ? 'No limit' : formatBudget(limit)}
    </strong>
    <small>
      Window ends (local time) {formatDate(window.window_ends_at)}
    </small>
    {#if note}<small class:danger-text={state === 'exhausted'}>
        {note}
      </small>{/if}
  </div>
{/snippet}

<div class="budget-detail" role="region" aria-label="Current spend budget">
  {@render budgetWindow('Daily', budget.daily, budgetWindowState(budget, 'daily'))}
  {#if budget.weekly}
    {@render budgetWindow('Weekly', budget.weekly, budgetWindowState(budget, 'weekly'))}
  {/if}
  {@render budgetWindow('Monthly', budget.monthly, budgetWindowState(budget, 'monthly'))}
  <div>
    <span>Unpriced attempts this budget month</span>
    <strong>{formatInteger(budget.unpriced_attempts)}</strong>
    <small>Unpriced attempts accrue 0 toward cost budgets.</small>
  </div>
</div>

<style>
  .budget-detail {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(13rem, 100%), 1fr));
    gap: var(--space-tight);
  }

  .budget-detail div {
    display: grid;
    align-content: start;
    gap: 0.25rem;
    padding: 0.875rem 1rem;
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }

  .budget-detail span,
  .budget-detail small {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }

  .budget-detail strong {
    font-size: var(--text-body);
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }

  .budget-detail .danger-text {
    color: var(--danger);
  }

  @media (max-width: 40rem) {
    .budget-detail {
      grid-template-columns: 1fr;
    }
  }
</style>
