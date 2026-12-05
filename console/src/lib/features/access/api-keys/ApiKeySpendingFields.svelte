<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import type { ApiKeyFormState } from './apiKeyPolicy.js';
  import type { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { currentBudgetLimit } from '#lib/features/budgets/budgetLimit.js';
  import { type listBudgetGroups } from '#lib/domain/budget-groups/api.js';
  import {
    budgetStateNote,
    budgetWindowState,
    type ApiKeyBudget,
    type BudgetState
  } from './budgetPresentation.js';
  import { formatBudget, formatDate, formatInteger } from '#lib/format.js';

  let {
    form = $bindable(),
    errors,
    canManage,
    editing,
    services,
    groups,
    matchingGroups
  }: {
    form: ApiKeyFormState;
    errors: Record<string, string>;
    canManage: boolean;
    editing: ApiKey | null;
    services: ReturnType<typeof useServiceCapabilities>;
    groups: {
      isPending: boolean;
      data?: Awaited<ReturnType<typeof listBudgetGroups>>;
    };
    matchingGroups: Awaited<ReturnType<typeof listBudgetGroups>>;
  } = $props();
</script>

<section aria-labelledby="budget-heading">
  <h2 id="budget-heading">Spending limits</h2>
  <p class="section-help">
    {#if services.limitsEnforced}Amounts use the installation currency and time
      zone. Requests are refused once the spend so far plus requests still
      running would pass the limit. These are estimates, so treat them as guard
      rails rather than invoice caps.{:else}Save daily and monthly budget
      amounts for future enforcement. Spending is not measured or restricted
      yet.{/if}
  </p>
  <div class="form-grid budget-inputs">
    <div class="form-field">
      <label for="budget-group">
        Shared budget group (optional)
      </label>{#if groups.isPending}<Skeleton
          label="Loading groups…"
          rows={1}
        />{:else}<select
          id="budget-group"
          bind:value={form.budgetGroupId}
          disabled={!canManage}
        >
          <option value="">No shared group</option>
          {#each matchingGroups as group (group.id)}<option value={group.id}>
              {group.name}
            </option>{/each}
        </select><small>
          All keys in the group share its cost budget and keep their own limits.
        </small>{/if}
    </div>
    <InputField
      label="Daily cost budget (optional)"
      error={errors.dailyCostLimit}
      inputmode="decimal"
      placeholder="10.00"
      bind:value={form.dailyCostLimit}
      disabled={!canManage}
    />
    <InputField
      label="Weekly cost budget (optional)"
      error={errors.weeklyCostLimit}
      inputmode="decimal"
      placeholder="100.00"
      bind:value={form.weeklyCostLimit}
      disabled={!canManage}
    />
    <InputField
      label="Monthly cost budget (optional)"
      error={errors.monthlyCostLimit}
      inputmode="decimal"
      placeholder="100.00"
      bind:value={form.monthlyCostLimit}
      disabled={!canManage}
    />
  </div>
  {#snippet budgetWindow(
    label: string,
    window: ApiKeyBudget['daily'],
    state: BudgetState
  )}
    {@const note = budgetStateNote(state)}
    {@const limit = currentBudgetLimit(window)}
    <div>
      <span>{label} accrued / limit</span>
      <strong class:danger-text={state === 'exhausted'}>
        {formatBudget(window.accrued)} / {limit === null
          ? 'No limit'
          : formatBudget(limit)}
      </strong>
      <small>
        Window ends (local time) {formatDate(window.window_ends_at)}
      </small>
      {#if note}<small class:danger-text={state === 'exhausted'}>
          {note}
        </small>{/if}
    </div>
  {/snippet}

  {#if editing && services.limitsEnforced}
    {@const daily = budgetWindowState(editing.budget, 'daily')}
    {@const monthly = budgetWindowState(editing.budget, 'monthly')}
    <div class="budget-detail" role="region" aria-label="Current spend budget">
      {@render budgetWindow('Daily', editing.budget.daily, daily)}
      {#if editing.budget.weekly}
        {@render budgetWindow(
          'Weekly',
          editing.budget.weekly,
          budgetWindowState(editing.budget, 'weekly')
        )}
      {/if}
      {@render budgetWindow('Monthly', editing.budget.monthly, monthly)}
      <div>
        <span>Unpriced attempts this budget month</span>
        <strong>{formatInteger(editing.budget.unpriced_attempts)}</strong>
        <small>Unpriced attempts accrue 0 toward cost budgets.</small>
      </div>
    </div>
  {/if}
</section>

<style>
  .budget-detail {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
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
