<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import BudgetStatus from '#lib/features/budgets/BudgetStatus.svelte';
  import { currentBudgetLimit, rolloverText } from '#lib/features/budgets/budgetLimit.js';
  import {
    budgetState,
    budgetStateNote,
    budgetWindowState,
    type ApiKeyBudget,
    type BudgetState
  } from './budgetPresentation.js';
  import { formatBudget, formatDate, formatInteger } from '#lib/format.js';

  let {
    budget,
    budgetDuration = null,
    spendResetAt = null,
    modelLimitNames = [],
    canReset = false,
    resetting = false,
    onResetSpend
  }: {
    budget: ApiKeyBudget;
    budgetDuration?: string | null;
    spendResetAt?: string | null;
    modelLimitNames?: string[];
    canReset?: boolean;
    resetting?: boolean;
    onResetSpend?: (model?: string) => void | Promise<void>;
  } = $props();

  const duration = $derived(
    budget.total?.budget_duration === undefined ? budgetDuration : budget.total.budget_duration
  );
  let selectedModel = $state('');
  let confirmingReset = $state(false);

  $effect(() => {
    if (selectedModel && !modelLimitNames.includes(selectedModel)) {
      selectedModel = '';
    }
  });

  const resetScopeLabel = $derived(selectedModel ? `model "${selectedModel}"` : 'all budget windows on this key');
</script>

{#snippet budgetWindow(label: string, window: ApiKeyBudget['daily'], state: BudgetState, windowCaption?: string)}
  {@const note = budgetStateNote(state)}
  {@const adjustment = rolloverText(window.rollover_adjustment)}
  {@const limit = currentBudgetLimit(window)}
  <div>
    <span>{label} accrued / limit</span>
    <strong class:danger-text={state === 'exhausted'}>
      {formatBudget(window.accrued)} / {limit === null ? 'No limit' : formatBudget(limit)}
    </strong>
    <small>
      {windowCaption ?? `Window ends (local time) ${formatDate(window.window_ends_at)}`}
    </small>
    {#if adjustment}<small>{adjustment}</small>{/if}
    {#if note}<small class:danger-text={state === 'exhausted'}>
        {note}
      </small>{/if}
  </div>
{/snippet}

<div class="budget-detail" role="region" aria-label="Current spend budget">
  {#if budget.enforcement_state && budgetState(budget) !== 'unlimited'}
    <div><span>Enforcement</span><BudgetStatus report={budget} /></div>
  {/if}
  {@render budgetWindow('Daily', budget.daily, budgetWindowState(budget, 'daily'))}
  {#if budget.weekly}
    {@render budgetWindow('Weekly', budget.weekly, budgetWindowState(budget, 'weekly'))}
  {/if}
  {@render budgetWindow('Monthly', budget.monthly, budgetWindowState(budget, 'monthly'))}
  {#if budget.total}
    {@render budgetWindow(
      duration ? `Total (${duration})` : 'Lifetime',
      budget.total,
      budgetWindowState(budget, 'total'),
      duration
        ? `Window ends (local time) ${formatDate(budget.total.window_ends_at)}`
        : spendResetAt
          ? `Non-resetting cap · last reset ${formatDate(spendResetAt)}`
          : 'Non-resetting lifetime cap'
    )}
  {/if}
  <div>
    <span>Unpriced attempts this budget month</span>
    <strong>{formatInteger(budget.unpriced_attempts)}</strong>
    <small>Unpriced attempts accrue 0 toward cost budgets.</small>
  </div>
</div>

{#if canReset && onResetSpend}
  <div class="spend-reset" oninput={(event) => event.stopPropagation()} onchange={(event) => event.stopPropagation()}>
    <div class="spend-reset-info">
      <strong>Reset spend</strong>
      <small>
        Zeros accrued spend from now forward without deleting historical usage records.
        {#if spendResetAt}Last reset {formatDate(spendResetAt)}.{/if}
      </small>
    </div>
    <div class="spend-reset-controls">
      {#if modelLimitNames.length > 0}
        <SelectField
          inline
          label="Reset scope"
          placeholder="All budget windows"
          bind:value={selectedModel}
          disabled={resetting}
          options={modelLimitNames.map((model) => ({ value: model, label: `Model: ${model}` }))}
        />
      {/if}
      <Button
        variant="secondary"
        type="button"
        disabled={resetting}
        aria-busy={resetting}
        onclick={() => (confirmingReset = true)}
      >
        {resetting ? 'Resetting…' : 'Reset spend'}
      </Button>
    </div>
  </div>
{/if}

{#if confirmingReset}
  <ConfirmDialog
    title="Reset API key spend?"
    body={`This zeroes accrued spend for ${resetScopeLabel} from now forward. Historical usage records are preserved for billing and auditing.`}
    confirmLabel="Reset spend"
    danger
    disabled={resetting}
    onSettle={(confirmed) => {
      confirmingReset = false;
      if (confirmed) void onResetSpend?.(selectedModel || undefined);
    }}
  />
{/if}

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
  .budget-detail small,
  .spend-reset small {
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

  .spend-reset {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    min-width: 0;
    max-width: 100%;
    padding: 0.875rem 1rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
  }

  .spend-reset-info {
    display: grid;
    min-width: 0;
    gap: 0.125rem;
  }

  .spend-reset-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
    max-width: 100%;
  }

  .spend-reset-controls :global(select) {
    min-width: 0;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  @media (max-width: 40rem) {
    .budget-detail {
      grid-template-columns: 1fr;
    }
  }
</style>
