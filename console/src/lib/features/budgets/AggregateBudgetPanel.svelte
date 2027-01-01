<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import BudgetStatus from './BudgetStatus.svelte';
  import { rolloverText } from './budgetLimit.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { projectKeys } from '#lib/domain/projects/api.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { formatDate } from '#lib/format.js';
  import { notificationQueries } from '#lib/features/notifications/api.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { getBudget, putBudget, resetBudget, type AggregateBudget, type BudgetPolicy } from './api';
  import {
    aggregateBudgetDraft,
    aggregateBudgetPolicy,
    aggregateBudgetServerFields,
    validateAggregateBudget,
    type AggregateBudgetField
  } from './aggregateBudgetDraft';
  import { aggregateBudgetKeys } from './api';
  import BudgetBehaviorFields from './BudgetBehaviorFields.svelte';
  import { costBasisLabels } from './limitForm';
  import InlineThresholdAlerts from './InlineThresholdAlerts.svelte';
  import {
    formatAlertSyncFailure,
    syncInlineAlerts,
    type BudgetSubjectKind,
    type SyncInlineAlertsResult
  } from './inlineAlerts';
  import { useInlineAlerts } from './inlineAlerts.svelte.js';

  let {
    projectId,
    organizationId,
    editable = true
  }: { organizationId?: string; projectId?: string; editable?: boolean } = $props();
  const services = useServiceCapabilities();
  const access = useRole();
  const client = useQueryClient();
  const title = $derived(organizationId ? 'Organization budget' : projectId ? 'Project budget' : 'Installation budget');
  const subjectKind = $derived<BudgetSubjectKind>(
    organizationId ? 'organization' : projectId ? 'project' : 'installation'
  );
  const resetRoute = $derived(
    organizationId
      ? 'POST /api/v1/organizations/{organization_id}/budget/reset-spend'
      : projectId
        ? 'POST /api/v1/projects/{project_id}/budget/reset-spend'
        : 'POST /api/v1/budgets/installation/reset-spend'
  );
  const canReset = $derived(editable && access.allows(resetRoute));
  const scopeProjectId = $derived(projectId ?? null);
  const budgetKey = $derived(aggregateBudgetKeys.detail(organizationId ?? projectId ?? 'installation'));
  const query = createQuery(() => ({
    queryKey: budgetKey,
    queryFn: ({ signal }) => getBudget(projectId, signal, organizationId)
  }));
  const subjectId = $derived(organizationId ?? projectId ?? query.data?.subject_id ?? '');
  const spendResetAt = $derived(query.data?.spend_reset_at ?? null);
  let confirmingReset = $state(false);
  let resetting = $state(false);

  const alerts = useInlineAlerts({
    subjectKind: () => subjectKind,
    subjectId: () => subjectId,
    projectId: () => scopeProjectId,
    canManage: () => editable,
    requireSubjectId: () => true
  });

  const usage = $derived(query.data?.usage);
  function accrued(
    window: AggregateBudget['usage']['daily'] | NonNullable<AggregateBudget['usage']['total']> | undefined,
    period: string
  ) {
    const adjustment = rolloverText(window?.rollover_adjustment, 'USD');
    return [`${window?.accrued ?? '0'} USD accrued ${period}.`, adjustment].filter(Boolean).join(' ');
  }
  let draft = $state(aggregateBudgetDraft());
  let etag = $state('');
  let saved = $state.raw<BudgetPolicy | null>(null);
  const action = useAction<AggregateBudgetField>();
  const dirty = $derived(
    Boolean(etag) && editable && (hasChanges(saved, aggregateBudgetPolicy(draft)) || alerts.dirty)
  );
  guardUnsavedChanges(() => dirty, { includeSearch: true });
  function load(value: AggregateBudget) {
    draft = aggregateBudgetDraft(value.policy);
    etag = value.etag;
    saved = aggregateBudgetPolicy(draft);
  }
  $effect(() => {
    const latest = query.data;
    if (!latest || latest.etag === etag) return;
    if (!etag || !hasChanges(saved, aggregateBudgetPolicy(draft))) load(latest);
    else if (!hasChanges(saved, aggregateBudgetPolicy(aggregateBudgetDraft(latest.policy)))) etag = latest.etag;
  });

  async function reload() {
    const result = await query.refetch();
    if (!result.isSuccess) return;
    load(result.data);
    action.reset();
    await alerts.reload();
  }
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy || !editable) return;
    alerts.clearErrors();
    const checked = validateAggregateBudget(draft);
    if (!action.check(checked)) return focusFormError(form);

    if (!alerts.validate()) return focusFormError(form);

    const plan = alerts.buildPlan();
    const budgetChanged = hasChanges(saved, aggregateBudgetPolicy(draft));
    const shouldSaveBudget = budgetChanged || !plan;
    let alertSyncFailed = false;

    const accepted = await action.run(
      async () => {
        let budgetSaved = false;
        if (shouldSaveBudget) {
          const value = await putBudget(projectId, etag, checked.value, organizationId);
          budgetSaved = true;
          client.setQueryData(budgetKey, value);
          load(value);
          if (projectId || organizationId) await client.invalidateQueries({ queryKey: projectKeys.root });
        }
        let alertResult: SyncInlineAlertsResult | null = null;
        if (plan) {
          alertResult = await syncInlineAlerts({
            initialRules: plan.initialRules,
            rows: plan.rows,
            subjectKind,
            subjectId,
            projectId: scopeProjectId,
            subjectLabel: title
          });
        }
        return { budgetSaved, alertResult };
      },
      async ({ budgetSaved, alertResult }) => {
        if (!alertResult || alertResult.ok) {
          if (plan) {
            alerts.markSaved();
            await client.invalidateQueries({ queryKey: notificationQueries.root });
          }
          notify(`${title} saved.`);
          return;
        }
        alertSyncFailed = true;
        alerts.reconcile(alertResult, formatAlertSyncFailure(alertResult, { budgetSaved, subjectLabel: title }));
        await client.invalidateQueries({ queryKey: notificationQueries.root });
      },
      { serverFields: aggregateBudgetServerFields }
    );
    if (!accepted || alertSyncFailed) await focusFormError(form);
  }

  async function resetSpend() {
    if (action.busy || resetting || !canReset) return;
    resetting = true;
    try {
      await action.run(
        async () => {
          await resetBudget(projectId, etag, organizationId);
          await query.refetch();
          if (projectId || organizationId) await client.invalidateQueries({ queryKey: projectKeys.root });
        },
        () => {
          notify(`${title} spend reset.`);
        }
      );
    } finally {
      resetting = false;
    }
  }
</script>

<section class="section" aria-label={title}>
  <div class="budget-header">
    <h2>{title}</h2>
    {#if usage && query.data?.policy}
      <BudgetStatus
        report={usage}
        configuredMode={query.data.policy.enforcement_mode}
        enabled={services.limitsEnforced}
      />
    {/if}
  </div>
  <QueryView
    query={{
      isPending: query.isPending,
      isError: query.isError,
      isRefetchError: query.isRefetchError,
      error: query.error,
      refetch: reload
    }}
    loading="Loading budget…"
    retryLabel="Retry budget"
    keepOnRefreshError
  >
    <form class="stack" onsubmit={submit}>
      <fieldset disabled={action.busy || !editable} class="budget-fields">
        <div class="budget-policy-row">
          <SelectField
            label="Budget basis"
            hint={(query.data?.usage as { cost_basis?: string }).cost_basis === 'charge'
              ? 'Enforced on consumer charge.'
              : 'Enforced on provider cost.'}
            options={costBasisLabels}
            bind:value={draft.cost_basis}
          />
          <BudgetBehaviorFields
            bind:form={draft}
            bind:mode={draft.enforcement_mode}
            errors={action.fieldErrors}
            modeError={action.fieldErrors.enforcement_mode}
          />
        </div>
        <div class="budget-limits-row">
          <InputField
            label="Daily cost limit (USD)"
            error={action.fieldErrors.daily_cost_limit}
            hint={accrued(usage?.daily, 'this day')}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.daily_cost_limit}
          />
          <InputField
            label="Weekly cost limit (USD)"
            error={action.fieldErrors.weekly_cost_limit}
            hint={accrued(usage?.weekly, 'this ISO week')}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.weekly_cost_limit}
          />
          <InputField
            label="Monthly cost limit (USD)"
            error={action.fieldErrors.monthly_cost_limit}
            hint={accrued(usage?.monthly, 'this month')}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.monthly_cost_limit}
          />
          <InputField
            label="Total / lifetime cost limit (USD)"
            error={action.fieldErrors.total_cost_limit}
            hint={usage?.total
              ? accrued(
                  usage.total,
                  usage.total.budget_duration && usage.total.window_ends_at
                    ? `(resets ${formatDate(usage.total.window_ends_at)})`
                    : '(lifetime)'
                )
              : 'Non-resetting lifetime cap unless budget duration is set.'}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.total_cost_limit}
          />
          <InputField
            label="Budget duration"
            error={action.fieldErrors.budget_duration}
            hint="Optional rolling interval (e.g. 1h, 10d, 30d; 1m–3650d). Leave blank for lifetime."
            placeholder="Lifetime"
            bind:value={draft.budget_duration}
          />
        </div>
      </fieldset>
      <p class="section-help">
        Blank removes cap without resetting spend. Unpriced this month: {query.data?.usage.unpriced_attempts ?? 0}.
        {#if spendResetAt}Last reset {formatDate(spendResetAt)}.{/if}
      </p>

      {#if canReset}
        <div class="spend-reset">
          <div class="spend-reset-info">
            <strong>Reset spend</strong>
            <small>Zeros accrued spend from now forward without deleting historical usage records.</small>
          </div>
          <Button
            variant="secondary"
            type="button"
            disabled={action.busy || resetting}
            busy={resetting}
            onclick={() => (confirmingReset = true)}
          >
            {resetting ? 'Resetting…' : 'Reset spend'}
          </Button>
        </div>
      {/if}

      {#if alerts.canRead && subjectId}
        <InlineThresholdAlerts controller={alerts} busy={action.busy} />
      {/if}

      <FormErrorSummary message={action.error || alerts.error} />

      <FormActions submit={editable ? `Save ${title.toLowerCase()}` : undefined} busy={action.busy}>
        <Button disabled={action.busy} busy={query.isFetching} onclick={reload}>Reload budget</Button>
      </FormActions>
    </form>
  </QueryView>

  {#if confirmingReset}
    <ConfirmDialog
      title={`Reset ${title.toLowerCase()} spend?`}
      body={`This zeroes accrued spend for this ${subjectKind} budget from now forward. Historical usage records are preserved for billing and auditing.`}
      confirmLabel="Reset spend"
      danger
      disabled={resetting}
      onSettle={(confirmed) => {
        confirmingReset = false;
        if (confirmed) void resetSpend();
      }}
    />
  {/if}
</section>

<style>
  section {
    border-top: 1px solid var(--border);
    padding-top: 1.5rem;
  }
  .budget-header {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    flex-wrap: wrap;
  }
  .budget-header h2 {
    margin: 0;
  }
  form {
    margin-top: var(--space);
  }
  .budget-fields {
    display: flex;
    flex-direction: column;
    gap: 1rem;
  }
  .budget-policy-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 16rem), 1fr));
    gap: 1rem;
  }
  .budget-limits-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 14rem), 1fr));
    gap: 1rem;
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
  .spend-reset small {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
</style>
