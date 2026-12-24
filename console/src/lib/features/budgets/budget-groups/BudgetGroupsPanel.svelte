<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { currentBudgetLimit } from '../budgetLimit.js';
  import { costBasisLabels, limitFields } from '../limitForm.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { retireBudgetGroup, createBudgetGroup, updateBudgetGroup } from '#lib/features/budgets/budget-groups/api.js';
  import { type BudgetGroup, budgetGroupKeys, budgetGroupQueries } from '#lib/domain/budget-groups/api.js';
  import { formatBudget, formatDate, formatInteger } from '#lib/format.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import BudgetGroupCreateDialog from './BudgetGroupCreateDialog.svelte';
  import {
    budgetGroupDraft,
    budgetGroupRowServerFields,
    budgetGroupServerFields,
    validateBudgetGroupChange,
    type BudgetGroupField
  } from './budgetGroupDraft';

  const create = useMutation<BudgetGroupField>();
  const edit = useAction<BudgetGroupField>();
  const id = $props.id();

  const services = useServiceCapabilities();
  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/budget-groups'));

  const groups = createQuery(budgetGroupQueries.all);
  const items = $derived(groups.data ?? []);

  let creating = $state(false);

  const rateFields = limitFields.filter((field) => field.numeric);

  let editingId = $state('');
  let editingGroup = $state.raw<BudgetGroup | null>(null);
  let editDraft = $state(budgetGroupDraft());
  let table = $state<HTMLTableElement>();

  function startEdit(group: BudgetGroup) {
    if (edit.busy) return;
    editingGroup = group;
    editingId = group.id;
    editDraft = budgetGroupDraft(group);
    edit.reset();
  }

  function submitCreate(input: Parameters<typeof createBudgetGroup>[0]) {
    if (!canManage) return Promise.resolve(false);
    return create.submit(
      input,
      (value, requestId) => createBudgetGroup(value, requestId),
      async () => {
        notify('Budget group created');
        await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root }, { throwOnError: true });
      },
      {
        acceptPrefix: 'Budget group created, but refreshing failed.',
        fallback: 'The budget group could not be created.',
        serverFields: budgetGroupServerFields
      }
    );
  }

  async function submitEdit(group: BudgetGroup) {
    if (!canManage || edit.busy || !editDraft.name.trim()) return;
    const current = editingGroup;
    if (!current || current.id !== group.id) return;
    const checked = validateBudgetGroupChange($state.snapshot(editDraft));
    if (!edit.check(checked)) {
      if (table) await focusFormError(table);
      return;
    }
    const saved = await edit.run(
      () => updateBudgetGroup(current, checked.value),
      async () => {
        editingId = '';
        editingGroup = null;
        notify('Budget group updated.');
        await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root }, { throwOnError: true });
      },
      {
        acceptPrefix: 'Budget group updated, but refreshing failed.',
        fallback: 'The budget group could not be updated.',
        serverFields: budgetGroupRowServerFields
      }
    );
    if (!saved && table) await focusFormError(table);
  }
</script>

{#snippet rowField(field: 'name' | 'daily_cost_limit' | 'weekly_cost_limit' | 'monthly_cost_limit', label: string)}
  {@const error = edit.fieldErrors[field]}
  {@const errorId = `${id}-${field}-error`}
  <input
    aria-label={label}
    inputmode={field === 'name' ? undefined : 'decimal'}
    required={field === 'name'}
    bind:value={editDraft[field]}
    disabled={edit.busy}
    aria-invalid={error ? 'true' : undefined}
    aria-describedby={error ? errorId : undefined}
  />
  <FieldError id={errorId} message={error} />
{/snippet}

<section aria-labelledby="budget-groups-heading">
  <div class="toolbar">
    <h2 id="budget-groups-heading" class="sr-only">Budget groups</h2>
    {#if !services.limitsEnforced}
      <p class="section-help">Limits are saved but not enforced on this installation.</p>
    {/if}
    {#if canManage}<div class="page-actions">
        <Button
          variant="primary"
          onclick={() => {
            create.dismiss();
            creating = true;
          }}
        >
          New group
        </Button>
      </div>{/if}
  </div>

  {#if !creating}<FormErrorSummary message={create.error || edit.error} />{/if}

  {#if creating}
    <BudgetGroupCreateDialog action={create} onClose={() => (creating = false)} onSubmit={submitCreate} />
  {/if}

  <QueryTable
    emptyText="Create a budget group to share limits across API keys."
    query={groups}
    rows={items}
    key={(group) => group.id}
    label="Budget groups"
    loading="Loading budget groups…"
    failure="Budget groups are unavailable."
    emptyWhen={!items.length}
    emptyTitle="No budget groups yet"
    bind:table
    columns={[
      'Name',
      'Project',
      'Daily',
      'Weekly',
      'Monthly',
      'Basis',
      'Unpriced',
      ...(canManage ? [{ label: 'Actions', hidden: true }] : [])
    ]}
  >
    {#snippet emptyAction()}
      {#if canManage}
        <Button
          variant="primary"
          onclick={() => {
            create.dismiss();
            creating = true;
          }}
        >
          New group
        </Button>
      {/if}
    {/snippet}
    {#snippet row(group)}
      {#if editingId === group.id}
        <td>{@render rowField('name', 'Group name')}</td><td>
          {group.project_name ?? 'Installation-wide'}
        </td><td>
          {@render rowField('daily_cost_limit', 'Daily cost limit')}
        </td><td>
          {@render rowField('weekly_cost_limit', 'Weekly cost limit')}
        </td><td>
          {@render rowField('monthly_cost_limit', 'Monthly cost limit')}
        </td><td>
          <SelectField
            inline
            label="Budget basis"
            bind:value={editDraft.cost_basis}
            disabled={edit.busy}
            options={costBasisLabels}
          />
        </td><td>
          {formatInteger(group.budget.unpriced_attempts)}
        </td><td>
          <div class="page-actions">
            <Button busy={edit.busy} small variant="secondary" disabled={edit.busy} onclick={() => submitEdit(group)}>
              {edit.busy ? 'Saving…' : 'Save'}
            </Button>
            <Button
              small
              variant="quiet"
              disabled={edit.busy}
              onclick={() => {
                editingId = '';
                editingGroup = null;
              }}
            >
              Cancel
            </Button>
          </div>
        </td>
      {:else}
        <td>
          <strong>{group.name}</strong>{#if group.limit_template}<br /><small>
              Template: {group.limit_template}
            </small>{/if}{#each rateFields as { key, label } (key)}{#if group.effective_limits?.[key] != null}<br
              /><small>
                {label}: {group.effective_limits?.[key]}
              </small>{/if}{/each}
        </td><td>{group.project_name ?? 'Installation-wide'}</td><td>
          {formatBudget(group.budget.daily.accrued)} / {currentBudgetLimit(group.budget.daily) === null
            ? 'No limit'
            : formatBudget(currentBudgetLimit(group.budget.daily))}<br /><small>
            resets {formatDate(group.budget.daily.reset_at)}
          </small>
        </td><td>
          {#if group.budget.weekly}{formatBudget(group.budget.weekly.accrued)} / {currentBudgetLimit(
              group.budget.weekly
            ) === null
              ? 'No limit'
              : formatBudget(currentBudgetLimit(group.budget.weekly))}<br /><small>
              resets {formatDate(group.budget.weekly.reset_at)}
            </small>{:else}—{/if}
        </td><td>
          {formatBudget(group.budget.monthly.accrued)} / {currentBudgetLimit(group.budget.monthly) === null
            ? 'No limit'
            : formatBudget(currentBudgetLimit(group.budget.monthly))}<br /><small>
            resets {formatDate(group.budget.monthly.reset_at)}
          </small>
        </td><td>
          {group.budget.cost_basis === 'charge' ? 'Charge' : 'Cost'}
        </td><td>
          {formatInteger(group.budget.unpriced_attempts)}
        </td>{#if canManage}<td>
            <div class="page-actions">
              <Button busy={false} small variant="secondary" disabled={edit.busy} onclick={() => startEdit(group)}>
                Edit
              </Button>
              {#if access.allows('DELETE /api/v1/budget-groups/{budget_group_id}')}<ConfirmAction
                  small
                  danger
                  label="Retire budget group"
                  description={`Retire ${group.name}. Existing dependencies and history are checked before retirement`}
                  identity={`${group.id}:${group.etag}`}
                  run={(requestId) => retireBudgetGroup(group, requestId)}
                  done={async () => {
                    if (editingId === group.id) {
                      editingId = '';
                      editingGroup = null;
                    }
                    await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root });
                  }}
                />{/if}
            </div>
          </td>{/if}
      {/if}
    {/snippet}
    {#snippet after()}
      {#if items.some((group) => !group.budget.enforcement_active)}
        <p class="section-help enforcement-note">
          Limits are saved but not enforced on this installation, so accrued amounts are not live.
        </p>
      {/if}
    {/snippet}
  </QueryTable>
</section>

<style>
  .enforcement-note {
    margin-top: 0.75rem;
  }
</style>
