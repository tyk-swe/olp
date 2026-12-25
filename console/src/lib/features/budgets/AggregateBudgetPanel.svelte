<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { projectKeys } from '#lib/domain/projects/api.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { holds } from '#lib/session/authorization.js';
  import { createRule, deleteRule, notificationQueries, updateRule } from '#lib/features/notifications/api.js';
  import { canChangeNotification } from '#lib/features/notifications/presentation.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { getBudget, putBudget, type AggregateBudget, type BudgetPolicy } from './api';
  import {
    aggregateBudgetDraft,
    aggregateBudgetPolicy,
    aggregateBudgetServerFields,
    validateAggregateBudget,
    type AggregateBudgetField
  } from './aggregateBudgetDraft';
  import { aggregateBudgetKeys } from './api';
  import { costBasisLabels, enforcementModeLabels } from './limitForm';
  import InlineThresholdAlerts from './InlineThresholdAlerts.svelte';
  import {
    availableDestinations,
    formatAlertSyncFailure,
    inlineAlertRows,
    inlineAlertsChanged,
    matchingThresholdRules,
    syncInlineAlerts,
    validateInlineAlerts,
    type BudgetSubjectKind,
    type InlineAlertRow,
    type InlineAlertRowError,
    type SyncInlineAlertsResult
  } from './inlineAlerts';

  let {
    projectId,
    organizationId,
    editable = true
  }: { organizationId?: string; projectId?: string; editable?: boolean } = $props();
  const client = useQueryClient();
  const access = useRole();
  const title = $derived(organizationId ? 'Organization budget' : projectId ? 'Project budget' : 'Installation budget');
  const subjectKind = $derived<BudgetSubjectKind>(
    organizationId ? 'organization' : projectId ? 'project' : 'installation'
  );
  const scopeProjectId = $derived(projectId ?? null);
  const budgetKey = $derived(aggregateBudgetKeys.detail(organizationId ?? projectId ?? 'installation'));
  const query = createQuery(() => ({
    queryKey: budgetKey,
    queryFn: ({ signal }) => getBudget(projectId, signal, organizationId)
  }));
  const subjectId = $derived(organizationId ?? projectId ?? query.data?.subject_id ?? '');

  const canReadNotifications = $derived(
    access.allows('GET /api/v1/notifications/rules') && access.allows('GET /api/v1/notifications/destinations')
  );
  const canManageNotifications = $derived(access.allows('POST /api/v1/notifications/rules'));
  const installationWide = $derived(holds(access.user, 'settings'));
  const canEditAlerts = $derived(
    editable &&
      canChangeNotification(scopeProjectId, { project: canManageNotifications, installation: installationWide })
  );

  const rulesQuery = createQuery(() => ({
    ...notificationQueries.rules(),
    enabled: canReadNotifications && !!subjectId,
    notifyOnChangeProps: 'all'
  }));
  const destinationsQuery = createQuery(() => ({
    ...notificationQueries.destinations(),
    enabled: canReadNotifications && !!subjectId,
    notifyOnChangeProps: 'all'
  }));

  const matchedRules = $derived(matchingThresholdRules(rulesQuery.data ?? [], subjectKind, subjectId));
  const scopedDestinations = $derived(availableDestinations(destinationsQuery.data ?? [], scopeProjectId));
  const alertsUnavailable = $derived(rulesQuery.isError || destinationsQuery.isError);
  const alertsLoadError = $derived(rulesQuery.isError ? rulesQuery.error : destinationsQuery.error);
  const alertsRetrying = $derived(rulesQuery.isFetching || destinationsQuery.isFetching);

  let draft = $state(aggregateBudgetDraft());
  let etag = $state('');
  let saved = $state.raw<BudgetPolicy | null>(null);
  let alertRows = $state<InlineAlertRow[]>([]);
  let alertRowErrors = $state<Record<string, InlineAlertRowError>>({});
  let alertError = $state('');
  let alertsSignature = $state<string | null>(null);
  const action = useAction<AggregateBudgetField>();
  const dirty = $derived(
    Boolean(etag) &&
      editable &&
      (hasChanges(saved, aggregateBudgetPolicy(draft)) ||
        (canEditAlerts && canReadNotifications && !!subjectId && inlineAlertsChanged(matchedRules, alertRows)))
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
  $effect(() => {
    if (!rulesQuery.isSuccess) return;
    const signature = matchedRules.map((rule) => `${rule.id}:${rule.etag}`).join('|');
    if (signature === alertsSignature) return;
    if (alertsSignature === null || !inlineAlertsChanged(matchedRules, alertRows)) {
      alertRows = inlineAlertRows(matchedRules);
      alertRowErrors = {};
      alertError = '';
      alertsSignature = signature;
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

  async function reload() {
    const result = await query.refetch();
    if (!result.isSuccess) return;
    load(result.data);
    action.reset();
    alertRowErrors = {};
    alertError = '';
    if (canReadNotifications && subjectId) {
      const [rulesResult] = await Promise.all([rulesQuery.refetch(), destinationsQuery.refetch()]);
      if (rulesResult.isSuccess) {
        const nextRules = matchingThresholdRules(rulesResult.data, subjectKind, subjectId);
        alertRows = inlineAlertRows(nextRules);
        alertsSignature = nextRules.map((rule) => `${rule.id}:${rule.etag}`).join('|');
      }
    }
  }
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy || !editable) return;
    alertRowErrors = {};
    alertError = '';
    const checked = validateAggregateBudget(draft);
    if (!action.check(checked)) return focusFormError(form);

    const shouldSyncAlerts =
      canEditAlerts && canReadNotifications && !!subjectId && inlineAlertsChanged(matchedRules, alertRows);
    if (shouldSyncAlerts) {
      const alertCheck = validateInlineAlerts(alertRows);
      if (!alertCheck.ok) {
        alertRowErrors = alertCheck.rowErrors;
        alertError = alertCheck.summary;
        return focusFormError(form);
      }
    }

    const budgetChanged = hasChanges(saved, aggregateBudgetPolicy(draft));
    const shouldSaveBudget = budgetChanged || !shouldSyncAlerts;
    const snapshotRows = $state.snapshot(alertRows);
    const snapshotRules = matchedRules;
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
        if (shouldSyncAlerts) {
          alertResult = await syncInlineAlerts({
            initialRules: snapshotRules,
            rows: snapshotRows,
            subjectKind,
            subjectId,
            projectId: scopeProjectId,
            subjectLabel: title,
            create: createRule,
            update: updateRule,
            remove: deleteRule
          });
        }
        return { budgetSaved, alertResult };
      },
      async ({ budgetSaved, alertResult }) => {
        if (!alertResult || alertResult.ok) {
          if (shouldSyncAlerts) {
            alertsSignature = null;
            await client.invalidateQueries({ queryKey: notificationQueries.root });
          }
          notify(`${title} saved.`);
          return;
        }
        alertSyncFailed = true;
        alertRows = alertResult.reconciledRows;
        alertRowErrors = alertResult.rowErrors;
        alertError = formatAlertSyncFailure(alertResult, { budgetSaved, subjectLabel: title });
        await client.invalidateQueries({ queryKey: notificationQueries.root });
      },
      { serverFields: aggregateBudgetServerFields }
    );
    if (!accepted || alertSyncFailed) await focusFormError(form);
  }
</script>

<section class="section" aria-label={title}>
  <div class="budget-header">
    <h2>{title}</h2>
    {#if draft.enforcement_mode === 'soft'}
      <StatusBadge label="Soft cap active" tone="warning" />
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
          <SelectField
            label="Enforcement mode"
            error={action.fieldErrors.enforcement_mode}
            hint={draft.enforcement_mode === 'soft'
              ? 'Requests proceed past the limit; spend still accrues and alerts fire.'
              : 'Requests are rejected with HTTP 429 once the limit is reached.'}
            options={enforcementModeLabels}
            bind:value={draft.enforcement_mode}
          />
        </div>
        <div class="budget-limits-row">
          <InputField
            label="Daily cost limit (USD)"
            error={action.fieldErrors.daily_cost_limit}
            hint={`${query.data?.usage.daily.accrued ?? '0'} USD accrued this day.`}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.daily_cost_limit}
          />
          <InputField
            label="Weekly cost limit (USD)"
            error={action.fieldErrors.weekly_cost_limit}
            hint={`${query.data?.usage.weekly?.accrued ?? '0'} USD accrued this ISO week.`}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.weekly_cost_limit}
          />
          <InputField
            label="Monthly cost limit (USD)"
            error={action.fieldErrors.monthly_cost_limit}
            hint={`${query.data?.usage.monthly.accrued ?? '0'} USD accrued this month.`}
            inputmode="decimal"
            placeholder="Unlimited"
            bind:value={draft.monthly_cost_limit}
          />
        </div>
      </fieldset>
      <p class="section-help">
        Blank removes cap without resetting spend. Unpriced this month: {query.data?.usage.unpriced_attempts ?? 0}.
      </p>

      {#if canReadNotifications && subjectId}
        <InlineThresholdAlerts
          bind:rows={alertRows}
          destinations={scopedDestinations}
          editable={canEditAlerts}
          busy={action.busy}
          loading={rulesQuery.isPending || destinationsQuery.isPending}
          unavailable={alertsUnavailable}
          error={alertsLoadError}
          retrying={alertsRetrying}
          onRetry={retryAlerts}
          rowErrors={alertRowErrors}
        />
      {/if}

      <FormErrorSummary message={action.error || alertError} />

      <FormActions submit={editable ? `Save ${title.toLowerCase()}` : undefined} busy={action.busy}>
        <Button disabled={action.busy} busy={query.isFetching} onclick={reload}>Reload budget</Button>
      </FormActions>
    </form>
  </QueryView>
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
</style>
