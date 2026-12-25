<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { currentBudgetLimit } from '../budgetLimit.js';
  import { costBasisLabels, enforcementModeLabels, limitFields } from '../limitForm.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { holds } from '#lib/session/authorization.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { retireBudgetGroup, createBudgetGroup, updateBudgetGroup } from '#lib/features/budgets/budget-groups/api.js';
  import { type BudgetGroup, budgetGroupKeys, budgetGroupQueries } from '#lib/domain/budget-groups/api.js';
  import { createRule, deleteRule, notificationQueries, updateRule } from '#lib/features/notifications/api.js';
  import { canChangeNotification } from '#lib/features/notifications/presentation.js';
  import { formatBudget, formatDate, formatInteger } from '#lib/format.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import BudgetGroupCreateDialog from './BudgetGroupCreateDialog.svelte';
  import InlineThresholdAlerts from '../InlineThresholdAlerts.svelte';
  import {
    availableDestinations,
    formatAlertSyncFailure,
    inlineAlertRows,
    inlineAlertsChanged,
    matchingThresholdRules,
    syncInlineAlerts,
    validateInlineAlerts,
    type InlineAlertRow,
    type InlineAlertRowError,
    type SyncInlineAlertsResult
  } from '../inlineAlerts';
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
  const canReadNotifications = $derived(
    access.allows('GET /api/v1/notifications/rules') && access.allows('GET /api/v1/notifications/destinations')
  );
  const canManageNotifications = $derived(access.allows('POST /api/v1/notifications/rules'));
  const installationWide = $derived(holds(access.user, 'settings'));

  const groups = createQuery(budgetGroupQueries.all);
  const items = $derived(groups.data ?? []);

  let creating = $state(false);

  const rateFields = limitFields.filter((field) => field.numeric);

  let editingId = $state('');
  let editingGroup = $state.raw<BudgetGroup | null>(null);
  let editDraft = $state(budgetGroupDraft());
  let editAlertRows = $state<InlineAlertRow[]>([]);
  let editAlertErrors = $state<Record<string, InlineAlertRowError>>({});
  let editAlertError = $state('');
  let editAlertsSignature = $state('');
  let section = $state<HTMLElement>();
  let table = $state<HTMLTableElement>();

  const rulesQuery = createQuery(() => ({
    ...notificationQueries.rules(),
    enabled: canReadNotifications && !!editingId,
    notifyOnChangeProps: 'all'
  }));
  const destinationsQuery = createQuery(() => ({
    ...notificationQueries.destinations(),
    enabled: canReadNotifications && !!editingId,
    notifyOnChangeProps: 'all'
  }));

  const editingMatchedRules = $derived(
    editingId ? matchingThresholdRules(rulesQuery.data ?? [], 'budget_group', editingId) : []
  );
  const editingDestinations = $derived(
    availableDestinations(destinationsQuery.data ?? [], editingGroup?.project_id ?? null)
  );
  const alertsUnavailable = $derived(rulesQuery.isError || destinationsQuery.isError);
  const alertsLoadError = $derived(rulesQuery.isError ? rulesQuery.error : destinationsQuery.error);
  const alertsRetrying = $derived(rulesQuery.isFetching || destinationsQuery.isFetching);
  const canEditGroupAlerts = $derived(
    canManage &&
      canChangeNotification(editingGroup?.project_id ?? null, {
        project: canManageNotifications,
        installation: installationWide
      })
  );

  $effect(() => {
    if (!editingId || !rulesQuery.isSuccess) return;
    const signature = `${editingId}:${editingMatchedRules.map((rule) => `${rule.id}:${rule.etag}`).join('|')}`;
    if (signature === editAlertsSignature) return;
    if (!editAlertsSignature.startsWith(`${editingId}:`) || !inlineAlertsChanged(editingMatchedRules, editAlertRows)) {
      editAlertRows = inlineAlertRows(editingMatchedRules);
      editAlertErrors = {};
      editAlertError = '';
      editAlertsSignature = signature;
    }
  });

  async function retryAlerts() {
    const refetches: Promise<unknown>[] = [];
    if (rulesQuery.isError) refetches.push(rulesQuery.refetch());
    if (destinationsQuery.isError) refetches.push(destinationsQuery.refetch());
    if (refetches.length === 0) {
      refetches.push(rulesQuery.refetch(), destinationsQuery.refetch());
    }
    await Promise.all(refetches);
  }

  function startEdit(group: BudgetGroup) {
    if (edit.busy) return;
    editingGroup = group;
    editingId = group.id;
    editDraft = budgetGroupDraft(group);
    editAlertRows = inlineAlertRows(matchingThresholdRules(rulesQuery.data ?? [], 'budget_group', group.id));
    editAlertErrors = {};
    editAlertError = '';
    editAlertsSignature = '';
    edit.reset();
  }

  function cancelEdit() {
    editingId = '';
    editingGroup = null;
    editAlertRows = [];
    editAlertErrors = {};
    editAlertError = '';
    editAlertsSignature = '';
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
    editAlertErrors = {};
    editAlertError = '';
    const checked = validateBudgetGroupChange($state.snapshot(editDraft));
    if (!edit.check(checked)) return focusFormError(section ?? table);

    const shouldSyncAlerts =
      canEditGroupAlerts && canReadNotifications && inlineAlertsChanged(editingMatchedRules, editAlertRows);
    if (shouldSyncAlerts) {
      const alertCheck = validateInlineAlerts(editAlertRows);
      if (!alertCheck.ok) {
        editAlertErrors = alertCheck.rowErrors;
        editAlertError = alertCheck.summary;
        return focusFormError(section ?? table);
      }
    }

    const snapshotRows = $state.snapshot(editAlertRows);
    const snapshotRules = editingMatchedRules;
    let alertSyncFailed = false;

    const saved = await edit.run(
      async () => {
        const updated = await updateBudgetGroup(current, checked.value);
        if (editingGroup?.id === current.id) {
          editingGroup = { ...current, name: checked.value.name || current.name, etag: updated.etag };
        }
        await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root });
        if (shouldSyncAlerts) {
          return await syncInlineAlerts({
            initialRules: snapshotRules,
            rows: snapshotRows,
            subjectKind: 'budget_group',
            subjectId: current.id,
            projectId: current.project_id ?? null,
            subjectLabel: checked.value.name || current.name,
            create: createRule,
            update: updateRule,
            remove: deleteRule
          });
        }
        return null;
      },
      async (alertResult: SyncInlineAlertsResult | null) => {
        if (!alertResult || alertResult.ok) {
          cancelEdit();
          notify('Budget group updated.');
          if (shouldSyncAlerts) {
            await queryClient.invalidateQueries({ queryKey: notificationQueries.root });
          }
          return;
        }
        alertSyncFailed = true;
        editAlertRows = alertResult.reconciledRows;
        editAlertErrors = alertResult.rowErrors;
        editAlertError = formatAlertSyncFailure(alertResult, { budgetSaved: true, subjectLabel: 'Budget group' });
        await queryClient.invalidateQueries({ queryKey: notificationQueries.root });
      },
      {
        acceptPrefix: 'Budget group updated, but refreshing failed.',
        fallback: 'The budget group could not be updated.',
        serverFields: budgetGroupRowServerFields
      }
    );
    if (!saved || alertSyncFailed) await focusFormError(section ?? table);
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

<section bind:this={section} aria-labelledby="budget-groups-heading">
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

  {#if !creating}<FormErrorSummary message={create.error || edit.error || editAlertError} />{/if}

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
      'Mode',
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
          <SelectField
            inline
            label="Enforcement mode"
            bind:value={editDraft.enforcement_mode}
            disabled={edit.busy}
            options={enforcementModeLabels}
          />
        </td><td>
          {formatInteger(group.budget.unpriced_attempts)}
        </td><td>
          <div class="page-actions">
            <Button busy={edit.busy} small variant="secondary" disabled={edit.busy} onclick={() => submitEdit(group)}>
              {edit.busy ? 'Saving…' : 'Save'}
            </Button>
            <Button small variant="quiet" disabled={edit.busy} onclick={cancelEdit}>Cancel</Button>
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
          {#if group.enforcement_mode === 'soft'}
            <StatusBadge label="Soft cap" tone="warning" />
          {:else}
            Hard cap
          {/if}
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
                    if (editingId === group.id) cancelEdit();
                    await queryClient.invalidateQueries({ queryKey: budgetGroupKeys.root });
                  }}
                />{/if}
            </div>
          </td>{/if}
      {/if}
    {/snippet}
    {#snippet after()}
      {#if editingGroup && canReadNotifications}
        <div class="group-alerts-panel">
          <p class="section-help group-alerts-context">
            Threshold alerts for <strong>{editingGroup.name}</strong> (saved with this budget group):
          </p>
          <InlineThresholdAlerts
            bind:rows={editAlertRows}
            destinations={editingDestinations}
            editable={canEditGroupAlerts}
            busy={edit.busy}
            loading={rulesQuery.isPending || destinationsQuery.isPending}
            unavailable={alertsUnavailable}
            error={alertsLoadError}
            retrying={alertsRetrying}
            onRetry={retryAlerts}
            rowErrors={editAlertErrors}
          />
        </div>
      {/if}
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
  .group-alerts-panel {
    margin-top: 1rem;
    padding: 0.75rem 1rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
  }
  .group-alerts-context {
    margin: 0 0 0.5rem;
  }
</style>
