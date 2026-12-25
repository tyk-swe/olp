<script lang="ts">
  import { tick } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import Button from '#lib/components/Button.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { holds } from '#lib/session/authorization.js';
  const services = useServiceCapabilities();
  import { focusFormError, focusErrorSummary } from '#lib/editing/focusError.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import { notificationQueries } from '#lib/features/notifications/api.js';
  import { canChangeNotification } from '#lib/features/notifications/presentation.js';
  import { enforcementModeLabels } from '#lib/features/budgets/limitForm.js';
  import InlineThresholdAlerts from '#lib/features/budgets/InlineThresholdAlerts.svelte';
  import {
    availableDestinations,
    inlineAlertRows,
    inlineAlertsChanged,
    matchingThresholdRules,
    validateInlineAlerts,
    type InlineAlertRow,
    type InlineAlertsPlan,
    type InlineAlertRowError
  } from '#lib/features/budgets/inlineAlerts.js';

  import { createQuery } from '@tanstack/svelte-query';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import ApiKeyOverlaps from './ApiKeyOverlaps.svelte';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';

  import {
    compileApiKeyPolicy,
    createApiKeyFormState,
    type ApiKeyPolicyResult,
    type PolicyField
  } from '#lib/features/access/api-keys/apiKeyPolicy.js';
  import ApiKeyScopeFields from './ApiKeyScopeFields.svelte';
  import ApiKeyRateFields from './ApiKeyRateFields.svelte';
  import ApiKeySpendingFields from './ApiKeySpendingFields.svelte';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import { budgetGroupQueries } from '#lib/domain/budget-groups/api.js';

  let {
    editing,
    overlaps,
    budget,
    busy,
    submitError,
    canManage: permissionToManage,
    publicationBlocked = false,
    onSubmit,
    onSaved,
    onCancel,
    onResetSpend,
    canResetSpend = false,
    errors
  }: {
    editing: ApiKey | null;
    overlaps: ApiKey['active_overlaps'];
    budget: ApiKey['budget'] | undefined;
    busy: string;
    submitError: string;
    canManage: boolean;
    publicationBlocked?: boolean;
    onSubmit: (result: ApiKeyPolicyResult, alerts: InlineAlertsPlan | null) => boolean | Promise<boolean>;
    onSaved: () => void;
    onCancel: () => void;
    onResetSpend?: (model?: string) => void | Promise<void>;
    canResetSpend?: boolean;
    errors: FieldErrors<PolicyField>;
  } = $props();

  const access = useRole();
  const canManage = $derived(permissionToManage && !editing?.workload_issuer_id);
  const canReadNotifications = $derived(
    access.allows('GET /api/v1/notifications/rules') && access.allows('GET /api/v1/notifications/destinations')
  );
  const canManageNotifications = $derived(access.allows('POST /api/v1/notifications/rules'));
  const installationWide = $derived(holds(access.user, 'settings'));

  let form = $state(createApiKeyFormState());
  let dirty = $state(false);
  let editRevision = 0;
  let initialized = $state(false);
  let alertRows = $state<InlineAlertRow[]>([]);
  let alertRowErrors = $state<Record<string, InlineAlertRowError>>({});
  let alertError = $state('');
  let alertsSignature = $state('');
  let savedAlertRowsKey = $state('');
  const routes = createQuery(routeQueries.all);
  const groups = createQuery(budgetGroupQueries.all);

  const formProject = $derived(editing ? (editing.project_id ?? null) : form.projectId || null);
  const matchingGroups = $derived((groups.data ?? []).filter((group) => group.project_id === formProject));
  const canEditAlerts = $derived(
    canManage && canChangeNotification(formProject, { project: canManageNotifications, installation: installationWide })
  );

  const rulesQuery = createQuery(() => ({
    ...notificationQueries.rules(),
    enabled: canReadNotifications && Boolean(editing?.id),
    notifyOnChangeProps: 'all'
  }));
  const destinationsQuery = createQuery(() => ({
    ...notificationQueries.destinations(),
    enabled: canReadNotifications,
    notifyOnChangeProps: 'all'
  }));

  const matchedRules = $derived(
    editing?.id ? matchingThresholdRules(rulesQuery.data ?? [], 'api_key', editing.id) : []
  );
  const scopedDestinations = $derived(availableDestinations(destinationsQuery.data ?? [], formProject));
  const currentAlertRowsKey = $derived(
    alertRows
      .map((row) => `${row.ruleId ?? ''}:${row.window_kind}:${row.threshold_percent.trim()}:${row.destination_id}`)
      .join('|')
  );
  const alertsDirty = $derived(
    canEditAlerts &&
      canReadNotifications &&
      currentAlertRowsKey !== savedAlertRowsKey &&
      inlineAlertsChanged(matchedRules, alertRows)
  );

  $effect(() => {
    if (!formProject) form.allowedRouteGroups = '';
    if (form.budgetGroupId && groups.data && !matchingGroups.some((group) => group.id === form.budgetGroupId)) {
      form.budgetGroupId = '';
    }
  });

  $effect(() => {
    if (initialized) return;
    initialized = true;
    form = createApiKeyFormState(editing);
  });

  $effect(() => {
    if (!editing?.id || !rulesQuery.isSuccess) return;
    const signature = `${editing.id}:${matchedRules.map((rule) => `${rule.id}:${rule.etag}`).join('|')}`;
    if (signature === alertsSignature) return;
    if (!alertsSignature.startsWith(`${editing.id}:`) || !inlineAlertsChanged(matchedRules, alertRows)) {
      alertRows = inlineAlertRows(matchedRules);
      alertRowErrors = {};
      alertError = '';
      alertsSignature = signature;
    }
  });

  $effect(() => {
    if (editing || !destinationsQuery.data || !alertRows.length) return;
    const validIds = scopedDestinations.map((destination) => destination.id);
    if (alertRows.some((row) => row.destination_id && !validIds.includes(row.destination_id))) {
      alertRows = alertRows.map((row) =>
        row.destination_id && !validIds.includes(row.destination_id)
          ? { ...row, destination_id: validIds[0] ?? '' }
          : row
      );
    }
  });

  guardUnsavedChanges(() => dirty || alertsDirty);

  function touch() {
    editRevision++;
    dirty = true;
  }

  function toggle(list: string[], value: string, checked: boolean) {
    return checked ? [...new Set([...list, value])] : list.filter((item) => item !== value);
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();

    const formElement = event.currentTarget as HTMLFormElement;
    const root = formElement.closest('main') ?? formElement;

    if (!canManage || busy || publicationBlocked) return;

    alertRowErrors = {};
    alertError = '';

    const result = compileApiKeyPolicy(
      form,
      editing ? { kind: 'update', key: editing } : { kind: 'create' },
      holdsIncompleteDateTime(formElement)
    );
    const shouldSyncAlerts = canEditAlerts && canReadNotifications && inlineAlertsChanged(matchedRules, alertRows);
    if (shouldSyncAlerts) {
      const alertCheck = validateInlineAlerts(alertRows);
      if (!alertCheck.ok) {
        alertRowErrors = alertCheck.rowErrors;
        alertError = alertCheck.summary;
        if (!result.ok) await onSubmit(result, null);
        await tick();
        const advancedError = formElement.querySelector('details [aria-invalid="true"], details [data-error-summary]');
        advancedError?.closest('details')?.toggleAttribute('open', true);
        await focusFormError(root);
        return;
      }
    }
    const alertsPlan: InlineAlertsPlan | null = shouldSyncAlerts
      ? {
          initialRules: matchedRules,
          rows: $state.snapshot(alertRows),
          reconcile: (result) => {
            alertRows = result.reconciledRows;
            alertRowErrors = result.rowErrors;
          }
        }
      : null;
    const submittedRevision = editRevision;
    const saved = await onSubmit(result, alertsPlan);
    if (saved && editRevision === submittedRevision) {
      dirty = false;
      alertsSignature = '';
      savedAlertRowsKey = currentAlertRowsKey;
      onSaved();
    } else if (!saved) {
      await tick();
      const advancedError = formElement.querySelector('details [aria-invalid="true"], details [data-error-summary]');
      advancedError?.closest('details')?.toggleAttribute('open', true);
      await focusFormError(root);
    }
  }
</script>

<PageHeader
  title={editing ? (canManage ? 'Edit key' : 'Key details') : 'New API key'}
  description={!services.limitsEnforced ? 'Limits are saved but not enforced on this installation.' : undefined}
/>
{#if submitError || alertError}<div
    class="inline-problem"
    role="alert"
    tabindex="-1"
    data-error-summary
    use:focusErrorSummary
  >
    {submitError || alertError}
  </div>{/if}

<p class="sr-only" role="status">{busy ? 'Saving key policy…' : ''}</p>
<form class="card key-form" aria-busy={Boolean(busy)} onsubmit={submit} oninput={touch} onchange={touch} novalidate>
  <fieldset class="fields" disabled={Boolean(busy) || !canManage}>
    <section aria-labelledby="identity-heading">
      <h2 id="identity-heading">Basics</h2>
      <div class="form-grid">
        <InputField label="Key name" bind:value={form.name} disabled={!canManage} error={errors.name} />
        <DateTimeField
          label="Expires at (optional)"
          bind:value={form.expiresAt}
          disabled={!canManage}
          error={errors.expiresAt}
        />
        {#if !editing}<ProjectScopeField
            id="key-project"
            bind:value={form.projectId}
            disabled={!canManage}
          />{:else}<div class="form-field">
            <span class="muted">Project</span><span>
              {editing.project_name ?? 'Installation-wide'}
            </span>
          </div>{/if}
      </div>
    </section>
    <section aria-labelledby="routes-heading">
      <h2 id="routes-heading">Allowed routes</h2>
      <CheckField
        bind:checked={form.allowAllRoutes}
        disabled={Boolean(form.allowedRoutes.length || form.allowedRouteGroups.trim())}
        label="Allow all current and future routes in scope"
      />
      {#if errors.allowedRoutes}<p class="inline-problem" role="alert" tabindex="-1" data-error-summary>
          {errors.allowedRoutes}
        </p>{/if}
      {#if formProject}
        <InputField
          label="Allowed route groups"
          bind:value={form.allowedRouteGroups}
          error={errors.allowedRouteGroups}
          disabled={form.allowAllRoutes}
          hint="Comma-separated group names. Grants access in addition to selected routes."
        />
      {/if}
      <div class="routes">
        {#if routes.isPending}<Skeleton label="Loading routes…" rows={2} />{:else if routes.isError}<QueryError
            query={routes}
            message="Routes are unavailable, so route restrictions cannot be reviewed."
          />{:else}{#each routes.data ?? [] as route (route.id)}<CheckField
              checked={form.allowedRoutes.includes(route.slug)}
              disabled={!canManage || form.allowAllRoutes}
              onchange={(event) =>
                (form.allowedRoutes = toggle(form.allowedRoutes, route.slug, event.currentTarget.checked))}
            >
              <code>{route.slug}</code>
            </CheckField>
          {/each}{#if !routes.data?.length}
            <span>No routes are configured yet.</span>
          {/if}
        {/if}
      </div>
    </section>

    <section aria-labelledby="limits-heading">
      <div class="section-heading">
        <h2 id="limits-heading">Limits (optional)</h2>
        {#if form.enforcementMode === 'soft'}
          <StatusBadge label="Soft cap" tone="warning" />
        {/if}
      </div>
      <div class="form-grid">
        <InputField
          label="Requests per minute"
          type="number"
          min="1"
          inputmode="numeric"
          value={form.requestsPerMinute}
          oninput={(event) => (form.requestsPerMinute = event.currentTarget.value)}
          disabled={!canManage}
          error={errors.requestsPerMinute}
        />
        <InputField
          label="Tokens per minute"
          type="number"
          min="1"
          inputmode="numeric"
          value={form.tokensPerMinute}
          oninput={(event) => (form.tokensPerMinute = event.currentTarget.value)}
          disabled={!canManage}
          error={errors.tokensPerMinute}
        />
        <InputField
          label="Monthly cost budget"
          error={errors.monthlyCostLimit}
          inputmode="decimal"
          placeholder="100.00"
          bind:value={form.monthlyCostLimit}
          disabled={!canManage}
        />
        <SelectField
          label="Enforcement mode"
          error={errors.enforcementMode}
          hint={form.enforcementMode === 'soft'
            ? 'Requests proceed past the limit; spend still accrues and alerts fire.'
            : 'Requests are rejected with HTTP 429 once the limit is reached.'}
          options={enforcementModeLabels}
          bind:value={form.enforcementMode}
          disabled={!canManage}
        />
      </div>
      <p class="section-help">Leave blank for no limit. Budgets use the installation currency and time zone.</p>
      {#if budget && services.limitsEnforced}
        <ApiKeySpendingFields
          {budget}
          budgetDuration={editing?.budget_duration}
          spendResetAt={editing?.spend_reset_at}
          modelLimitNames={Object.keys(editing?.model_limits ?? {})}
          canReset={Boolean(editing && canManage && canResetSpend && onResetSpend)}
          resetting={busy === 'reset-spend'}
          {onResetSpend}
        />
      {/if}
      {#if canReadNotifications}
        <InlineThresholdAlerts
          bind:rows={alertRows}
          destinations={scopedDestinations}
          editable={canEditAlerts}
          busy={Boolean(busy)}
          loading={editing ? rulesQuery.isPending || destinationsQuery.isPending : destinationsQuery.isPending}
          unavailable={editing ? rulesQuery.isError || destinationsQuery.isError : destinationsQuery.isError}
          error={rulesQuery.isError ? rulesQuery.error : destinationsQuery.error}
          retrying={rulesQuery.isFetching || destinationsQuery.isFetching}
          onRetry={() =>
            Promise.all([
              rulesQuery.isError && rulesQuery.refetch(),
              destinationsQuery.isError && destinationsQuery.refetch()
            ])}
          rowErrors={alertRowErrors}
        />
      {/if}
    </section>
    <Advanced label="Advanced access & limits" defer={false}>
      <FormErrorSummary message={errors.advanced} />
      <ApiKeyScopeFields bind:form {errors} {canManage} projectId={formProject ?? ''} {toggle} {touch} />
      <ApiKeyRateFields bind:form {errors} {canManage} {groups} {matchingGroups} />
    </Advanced>
  </fieldset>
  <ApiKeyOverlaps overlaps={overlaps ?? []} />
  {#if publicationBlocked}<p class="section-help" role="status">
      Save the routing policy before publishing this key.
    </p>{/if}
  {#if canManage || !editing}<div class="form-actions is-sticky">
      <Button disabled={Boolean(busy)} onclick={onCancel}>Cancel</Button>
      <Button
        variant="primary"
        type="submit"
        disabled={!canManage || Boolean(busy) || publicationBlocked}
        aria-busy={busy === 'create' || busy === 'update'}
      >
        {busy === 'create'
          ? 'Creating securely…'
          : busy === 'update'
            ? 'Saving policy…'
            : editing
              ? 'Save and publish'
              : 'Create and show key'}
      </Button>
    </div>{/if}
</form>

<style>
  .key-form {
    display: grid;
    max-width: 66rem;
    gap: 1.5rem;
    margin-top: 1.5rem;
    padding: var(--pad-card);
  }

  .fields {
    display: grid;
    gap: 1.25rem;
  }

  .form-grid {
    grid-template-columns: repeat(auto-fit, minmax(min(16rem, 100%), 1fr));
  }

  .routes {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1.25rem;
  }

  .fields > section {
    display: grid;
    gap: var(--space);
  }

  .section-heading {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    flex-wrap: wrap;
  }

  .section-heading h2 {
    margin: 0;
  }

  .fields > section + section {
    padding-top: 1.25rem;
    border-top: 1px solid var(--border-hairline);
  }

  .form-actions {
    justify-content: flex-end;
  }
</style>
