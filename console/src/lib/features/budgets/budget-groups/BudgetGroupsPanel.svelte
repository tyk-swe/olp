<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { currentBudgetLimit } from '../budgetLimit.js';
  import { limitFields } from '../limitForm.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import {
    retireBudgetGroup,
    createBudgetGroup,
    updateBudgetGroup,
    type CreateBudgetGroupInput,
    type UpdateBudgetGroupInput
  } from '#lib/features/budgets/budget-groups/api.js';
  import { type BudgetGroup, budgetGroupKeys, budgetGroupQueries } from '#lib/domain/budget-groups/api.js';
  import { notificationQueries } from '#lib/features/notifications/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatBudget, formatDate, formatInteger } from '#lib/format.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import BudgetGroupCreateDialog from './BudgetGroupCreateDialog.svelte';
  import { InlineAlertSyncError, saveInlineAlertsAndInvalidate, type InlineAlertsPlan } from '../inlineAlerts.js';
  import { budgetGroupServerFields, type BudgetGroupField } from './budgetGroupDraft';

  type DrawerSubmitPayload =
    | { readonly kind: 'create'; readonly input: CreateBudgetGroupInput; readonly alerts: InlineAlertsPlan | null }
    | {
        readonly kind: 'update';
        readonly group: BudgetGroup;
        readonly input: UpdateBudgetGroupInput;
        readonly alerts: InlineAlertsPlan | null;
      };

  const drawerAction = useMutation<BudgetGroupField>();

  const services = useServiceCapabilities();
  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/budget-groups'));

  const groups = createQuery(budgetGroupQueries.all);
  const items = $derived(groups.data ?? []);

  let drawerOpen = $state(false);
  let editingGroup = $state.raw<BudgetGroup | null>(null);

  const rateFields = limitFields.filter((field) => field.kind === 'numeric');

  function openCreate() {
    if (drawerAction.busy) return;
    drawerAction.reset();
    editingGroup = null;
    drawerOpen = true;
  }

  function openEdit(group: BudgetGroup) {
    if (drawerAction.busy) return;
    drawerAction.reset();
    editingGroup = group;
    drawerOpen = true;
  }

  function closeDrawer() {
    drawerOpen = false;
    editingGroup = null;
    drawerAction.reset();
  }

  function createdGroupSnapshot(id: string, etag: string, input: CreateBudgetGroupInput): BudgetGroup {
    const now = new Date().toISOString();
    return {
      ...input,
      id,
      etag,
      name: input.name,
      project_id: input.project_id ?? null,
      project_name: null,
      created_at: now,
      created_by: access.user?.id ?? '',
      created_by_email: access.user?.email ?? '',
      updated_at: now,
      limit_template: input.limit_template ?? null,
      requests_per_minute: input.requests_per_minute ?? null,
      tokens_per_minute: input.tokens_per_minute ?? null,
      max_concurrency: input.max_concurrency ?? null,
      daily_cost_limit: input.daily_cost_limit ?? null,
      weekly_cost_limit: input.weekly_cost_limit ?? null,
      monthly_cost_limit: input.monthly_cost_limit ?? null,
      total_cost_limit: input.total_cost_limit ?? null,
      budget_duration: input.budget_duration ?? null,
      cost_basis: input.cost_basis ?? 'cost',
      enforcement_mode: input.enforcement_mode ?? 'hard',
      budget: {
        cost_basis: input.cost_basis ?? 'cost',
        enforcement_active: services.limitsEnforced,
        unpriced_attempts: 0,
        daily: { accrued: '0', limit: input.daily_cost_limit ?? null, remaining: null, reset_at: now },
        monthly: { accrued: '0', limit: input.monthly_cost_limit ?? null, remaining: null, reset_at: now }
      }
    };
  }

  function submitDrawer(payload: DrawerSubmitPayload) {
    if (!canManage) return Promise.resolve(false);
    if (payload.kind === 'create') {
      return drawerAction.submit(
        payload.input,
        async (value, requestId) => {
          const created = await createBudgetGroup(value, requestId);
          if (payload.alerts) {
            await saveInlineAlertsAndInvalidate(
              payload.alerts,
              {
                subjectKind: 'budget_group',
                subjectId: created.id,
                projectId: value.project_id ?? null,
                subjectLabel: value.name
              },
              {
                queryClient,
                invalidateKeys: [budgetGroupKeys.root],
                onError: () => {
                  editingGroup = createdGroupSnapshot(created.id, created.etag, value);
                }
              }
            );
          }
          return created;
        },
        async () => {
          notify('Budget group created');
          await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root }, { throwOnError: true });
          if (payload.alerts) {
            await queryClient.invalidateQueries({ queryKey: notificationQueries.root });
          }
        },
        {
          acceptPrefix: 'Budget group created, but refreshing failed.',
          fallback: 'The budget group could not be created.',
          serverFields: budgetGroupServerFields,
          failure: (cause, stage) =>
            cause instanceof InlineAlertSyncError
              ? `Budget group created, but threshold alerts could not be saved. ${errorMessage(cause)}`
              : stage === 'accept'
                ? `Budget group created, but refreshing failed. ${errorMessage(cause)}`
                : errorMessage(cause, 'The budget group could not be created.')
        }
      );
    }

    return drawerAction.run(
      async () => {
        const updated = await updateBudgetGroup(payload.group, payload.input);
        if (editingGroup?.id === payload.group.id) {
          editingGroup = {
            ...editingGroup,
            ...payload.input,
            etag: updated.etag,
            name: payload.input.name ?? editingGroup.name,
            limit_template:
              payload.input.limit_template !== undefined ? payload.input.limit_template : editingGroup.limit_template,
            requests_per_minute:
              payload.input.requests_per_minute !== undefined
                ? payload.input.requests_per_minute
                : editingGroup.requests_per_minute,
            tokens_per_minute:
              payload.input.tokens_per_minute !== undefined
                ? payload.input.tokens_per_minute
                : editingGroup.tokens_per_minute,
            max_concurrency:
              payload.input.max_concurrency !== undefined
                ? payload.input.max_concurrency
                : editingGroup.max_concurrency,
            daily_cost_limit:
              payload.input.daily_cost_limit !== undefined
                ? payload.input.daily_cost_limit
                : editingGroup.daily_cost_limit,
            weekly_cost_limit:
              payload.input.weekly_cost_limit !== undefined
                ? payload.input.weekly_cost_limit
                : editingGroup.weekly_cost_limit,
            monthly_cost_limit:
              payload.input.monthly_cost_limit !== undefined
                ? payload.input.monthly_cost_limit
                : editingGroup.monthly_cost_limit,
            total_cost_limit:
              payload.input.total_cost_limit !== undefined
                ? payload.input.total_cost_limit
                : editingGroup.total_cost_limit,
            budget_duration:
              payload.input.budget_duration !== undefined
                ? payload.input.budget_duration
                : editingGroup.budget_duration,
            cost_basis: payload.input.cost_basis ?? editingGroup.cost_basis,
            enforcement_mode: payload.input.enforcement_mode ?? editingGroup.enforcement_mode
          };
        }
        if (payload.alerts) {
          await saveInlineAlertsAndInvalidate(
            payload.alerts,
            {
              subjectKind: 'budget_group',
              subjectId: payload.group.id,
              projectId: payload.group.project_id ?? null,
              subjectLabel: payload.input.name || payload.group.name
            },
            { queryClient, invalidateKeys: [budgetGroupKeys.root] }
          );
        }
        return updated;
      },
      async () => {
        notify('Budget group updated.');
        await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root }, { throwOnError: true });
        if (payload.alerts) {
          await queryClient.invalidateQueries({ queryKey: notificationQueries.root });
        }
      },
      {
        acceptPrefix: 'Budget group updated, but refreshing failed.',
        fallback: 'The budget group could not be updated.',
        serverFields: budgetGroupServerFields,
        failure: (cause, stage) =>
          cause instanceof InlineAlertSyncError
            ? `Budget group updated, but threshold alerts could not be updated. ${errorMessage(cause)}`
            : stage === 'accept'
              ? `Budget group updated, but refreshing failed. ${errorMessage(cause)}`
              : errorMessage(cause, 'The budget group could not be updated.')
      }
    );
  }
</script>

<section aria-labelledby="budget-groups-heading">
  <div class="toolbar">
    <h2 id="budget-groups-heading" class="sr-only">Budget groups</h2>
    {#if !services.limitsEnforced}
      <p class="section-help">Limits are saved but not enforced on this installation.</p>
    {/if}
    {#if canManage}<div class="page-actions">
        <Button variant="primary" onclick={openCreate}>New group</Button>
      </div>{/if}
  </div>

  {#if !drawerOpen}<FormErrorSummary message={drawerAction.error} />{/if}

  {#if drawerOpen}
    <BudgetGroupCreateDialog
      editing={editingGroup}
      action={drawerAction}
      onClose={closeDrawer}
      onSubmit={submitDrawer}
    />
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
    columns={[
      'Name',
      'Project',
      'Daily',
      'Weekly',
      'Monthly',
      'Total',
      'Basis',
      'Mode',
      'Unpriced',
      ...(canManage ? [{ label: 'Actions', hidden: true }] : [])
    ]}
  >
    {#snippet emptyAction()}
      {#if canManage}
        <Button variant="primary" onclick={openCreate}>New group</Button>
      {/if}
    {/snippet}
    {#snippet row(group)}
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
        {#if group.budget.total}{formatBudget(group.budget.total.accrued)} / {group.budget.total.limit === null
            ? 'No limit'
            : formatBudget(group.budget.total.limit)}<br /><small>
            {#if group.budget.total.window_ends_at}
              resets {formatDate(group.budget.total.window_ends_at)}{#if group.budget.total.budget_duration}
                ({group.budget.total.budget_duration}){/if}
            {:else}
              Lifetime
            {/if}
          </small>{:else}—{/if}
      </td><td>
        {group.budget.cost_basis === 'charge' ? 'Charge' : 'Cost'}
      </td><td>
        {#if group.enforcement_mode === 'soft'}
          <StatusBadge label="Soft cap" tone="warning" />
        {:else if group.enforcement_mode === 'throttle'}
          <StatusBadge label="Throttle" tone="warning" />
        {:else}
          Hard cap
        {/if}
        {#if group.rollover_overspend || group.rollover_unused_cap != null}
          <small>Rollover enabled</small>
        {/if}
      </td><td>
        {formatInteger(group.budget.unpriced_attempts)}
      </td>{#if canManage}<td>
          <div class="page-actions">
            <Button
              busy={false}
              small
              variant="secondary"
              disabled={drawerAction.busy}
              srContext={group.name}
              onclick={() => openEdit(group)}
            >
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
                  if (editingGroup?.id === group.id) closeDrawer();
                  await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root });
                }}
              />{/if}
          </div>
        </td>{/if}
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
