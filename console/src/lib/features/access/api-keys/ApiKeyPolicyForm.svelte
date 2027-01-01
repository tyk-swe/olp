<script lang="ts">
  import { tick, type Snippet } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import InputField from '#lib/components/InputField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import Button from '#lib/components/Button.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  const services = useServiceCapabilities();
  import { focusFormError } from '#lib/editing/focusError.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { limitTemplateOptions, routeGroupOptions, routeSlugOptions } from '#lib/domain/options.js';
  import InlineThresholdAlerts from '#lib/features/budgets/InlineThresholdAlerts.svelte';
  import NamedLimitFields from '#lib/features/budgets/NamedLimitFields.svelte';
  import { namedLimitRowErrors, type NamedLimitRowError } from '#lib/features/budgets/namedLimits.js';
  import type { InlineAlertsPlan } from '#lib/features/budgets/inlineAlerts.js';
  import { useInlineAlerts } from '#lib/features/budgets/inlineAlerts.svelte.js';

  import { createQuery } from '@tanstack/svelte-query';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import {
    getOrganizationKeyGuardrailsPolicy,
    organizationKeys,
    type KeyGuardrailsPolicy
  } from '#lib/domain/organizations/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { hasActiveKeyGuardrails } from '#lib/features/access/organizations/keyGuardrailsDraft.js';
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
    modelLimitNames,
    busy,
    submitError,
    canManage: permissionToManage,
    onSubmit,
    onSaved,
    onCancel,
    onResetSpend,
    canResetSpend = false,
    errors,
    routingOverride
  }: {
    editing: ApiKey | null;
    overlaps: ApiKey['active_overlaps'];
    budget: ApiKey['budget'] | undefined;
    modelLimitNames?: string[];
    busy: string;
    submitError: string;
    canManage: boolean;
    onSubmit: (result: ApiKeyPolicyResult, alerts: InlineAlertsPlan | null) => boolean | Promise<boolean>;
    onSaved: () => void;
    onCancel: () => void;
    onResetSpend?: (model?: string) => void | Promise<void>;
    canResetSpend?: boolean;
    errors: FieldErrors<PolicyField>;
    routingOverride?: Snippet;
  } = $props();

  const canManage = $derived(permissionToManage && !editing?.workload_issuer_id);
  const access = useRole();

  let form = $state(createApiKeyFormState());
  let dirty = $state(false);
  let editRevision = 0;
  let initialized = $state(false);
  let routeLimitRowErrors = $state<Record<string, NamedLimitRowError>>({});
  let modelLimitRowErrors = $state<Record<string, NamedLimitRowError>>({});
  const groups = createQuery(budgetGroupQueries.all);
  const memberships = createQuery(projectQueries.memberships);

  const routeScopeItems = [
    { value: 'all', label: 'All routes in scope' },
    { value: 'selected', label: 'Selected routes and groups' }
  ] as const;

  const formProject = $derived(editing ? (editing.project_id ?? null) : form.projectId || null);
  const projectOrganizationId = $derived(
    formProject ? (memberships.data?.find((m) => m.id === formProject)?.organization_id ?? null) : null
  );
  const orgGuardrailsQuery = createQuery(() => ({
    queryKey: organizationKeys.keyGuardrailsPolicy(projectOrganizationId ?? ''),
    enabled:
      Boolean(projectOrganizationId) &&
      access.allows('GET /api/v1/organizations/{organization_id}/key-guardrails-policy'),
    retry: false,
    queryFn: ({ signal }) => getOrganizationKeyGuardrailsPolicy(projectOrganizationId ?? '', signal)
  }));
  const orgGuardrails = $derived<KeyGuardrailsPolicy | null>(
    orgGuardrailsQuery.data?.policy && hasActiveKeyGuardrails(orgGuardrailsQuery.data.policy)
      ? orgGuardrailsQuery.data.policy
      : null
  );
  const orgGuardrailsSummary = $derived.by(() => {
    const g = orgGuardrails;
    if (!g) return [] as string[];
    const items: string[] = [];
    if (g.daily_cost_limit) items.push(`daily cost ≤ ${g.daily_cost_limit}`);
    if (g.weekly_cost_limit) items.push(`weekly cost ≤ ${g.weekly_cost_limit}`);
    if (g.monthly_cost_limit) items.push(`monthly cost ≤ ${g.monthly_cost_limit}`);
    if (g.total_cost_limit) items.push(`total cost ≤ ${g.total_cost_limit}`);
    if (g.max_requests_per_minute) items.push(`RPM ≤ ${g.max_requests_per_minute}`);
    if (g.max_tokens_per_minute) items.push(`TPM ≤ ${g.max_tokens_per_minute}`);
    if (g.max_concurrency) items.push(`concurrency ≤ ${g.max_concurrency}`);
    if (g.max_expiry_days) items.push(`expiry ≤ ${g.max_expiry_days}d`);
    else if (g.require_expiry) items.push('expiry required');
    if (g.max_rotation_interval_days) items.push(`rotation ≤ ${g.max_rotation_interval_days}d`);
    if (g.forbid_allow_all_routes) items.push('all-routes disabled');
    if (g.required_attribution_keys?.length) {
      items.push(`required attribution: ${g.required_attribution_keys.join(', ')}`);
    }
    if (g.name_pattern) items.push(`name matches ${g.name_pattern}`);
    return items;
  });
  const expiryHint = $derived.by(() => {
    if (!orgGuardrails) return undefined;
    if (orgGuardrails.max_expiry_days) {
      return editing
        ? `Required · at most ${orgGuardrails.max_expiry_days} days from now.`
        : `At most ${orgGuardrails.max_expiry_days} days (defaults to ${orgGuardrails.max_expiry_days} days if omitted).`;
    }
    if (orgGuardrails.require_expiry) return 'Required by organization guardrails.';
    return undefined;
  });
  const matchingGroups = $derived((groups.data ?? []).filter((group) => group.project_id === formProject));
  const alerts = useInlineAlerts({
    subjectKind: () => 'api_key',
    subjectId: () => editing?.id ?? '',
    projectId: () => formProject,
    canManage: () => canManage,
    isCreate: () => !editing
  });
  const scopedAndAlertsCount = $derived(
    (form.limitTemplate.trim() ? 1 : 0) + form.routeLimits.length + form.modelLimits.length + alerts.rows.length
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

  guardUnsavedChanges(() => dirty || alerts.dirty);

  function touch(event?: Event) {
    if (
      event?.target instanceof Element &&
      (event.target.closest('.spend-reset') || event.target.closest('[data-routing-policy-editor]'))
    ) {
      return;
    }
    editRevision++;
    dirty = true;
  }

  function openDisclosuresWithErrors(container: ParentNode) {
    for (const el of container.querySelectorAll('details [aria-invalid="true"], details [data-error-summary]')) {
      let details = el.closest('details');
      while (details) {
        details.open = true;
        details = details.parentElement?.closest('details') ?? null;
      }
    }
  }

  function toggle(list: string[], value: string, checked: boolean) {
    return checked ? [...new Set([...list, value])] : list.filter((item) => item !== value);
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();

    const formElement = event.currentTarget as HTMLFormElement;
    const root = formElement.closest('main') ?? formElement;

    if (!canManage || busy) return;

    alerts.clearErrors();
    routeLimitRowErrors = namedLimitRowErrors(form.routeLimits, 'route');
    modelLimitRowErrors = namedLimitRowErrors(form.modelLimits, 'model');

    const result = compileApiKeyPolicy(
      form,
      editing ? { kind: 'update', key: editing } : { kind: 'create' },
      holdsIncompleteDateTime(formElement)
    );
    if (!alerts.validate()) {
      if (!result.ok) await onSubmit(result, null);
      await tick();
      openDisclosuresWithErrors(formElement);
      await focusFormError(root);
      return;
    }
    const alertsPlan = alerts.buildPlan();
    const submittedRevision = editRevision;
    const saved = await onSubmit(result, alertsPlan);
    if (saved && editRevision === submittedRevision) {
      dirty = false;
      alerts.markSaved();
      onSaved();
    } else if (!saved) {
      await tick();
      openDisclosuresWithErrors(formElement);
      await focusFormError(root);
    }
  }
</script>

<PageHeader
  title={editing ? (canManage ? 'Edit key' : 'Key details') : 'New API key'}
  description={!services.limitsEnforced ? 'Limits are saved but not enforced on this installation.' : undefined}
/>
<FormErrorSummary message={submitError || alerts.error} focus />

<p class="sr-only" role="status">{busy ? 'Saving key policy…' : ''}</p>
{#if orgGuardrails && orgGuardrailsSummary.length}
  <Callout tone="info" title="Organization key guardrails active">
    {orgGuardrailsSummary.join(' · ')}. Omitted optional fields use organization defaults on create.
  </Callout>
{/if}
<form class="card key-form" aria-busy={Boolean(busy)} onsubmit={submit} oninput={touch} onchange={touch} novalidate>
  <fieldset class="fields" disabled={Boolean(busy) || !canManage}>
    <section aria-labelledby="identity-heading">
      <h2 id="identity-heading">Basics</h2>
      <div class="form-grid">
        <InputField
          label="Key name"
          bind:value={form.name}
          disabled={!canManage}
          error={errors.name}
          hint={orgGuardrails?.name_pattern ? `Must match pattern: ${orgGuardrails.name_pattern}` : undefined}
        />
        <DateTimeField
          label={orgGuardrails?.require_expiry || orgGuardrails?.max_expiry_days
            ? 'Expires at'
            : 'Expires at (optional)'}
          bind:value={form.expiresAt}
          disabled={!canManage}
          error={errors.expiresAt}
          hint={expiryHint}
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
      <div class="section-heading routes-header">
        <h2 id="routes-heading">Allowed routes</h2>
        <SegmentedRadioGroup
          label="Route scope mode"
          hideLabel
          name="route-scope-mode"
          value={form.allowAllRoutes ? 'all' : 'selected'}
          items={routeScopeItems}
          disabled={!canManage}
          onChange={(mode) => {
            form.allowAllRoutes = mode === 'all';
            touch();
          }}
        />
      </div>
      <div class="form-grid route-pickers" class:is-single={!formProject}>
        <FormField
          label="Routes"
          error={errors.allowedRoutes}
          hint={orgGuardrails?.forbid_allow_all_routes
            ? 'Organization guardrails require explicit route or route group selection.'
            : form.allowAllRoutes
              ? 'All current and future routes in scope are allowed.'
              : 'Search and select allowed routes.'}
        >
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              multiple
              source={routeSlugOptions}
              emptyLabel="Search routes…"
              placeholder="Search routes…"
              manualLabel="Enter route slugs"
              manualPlaceholder="openai/*, anthropic/claude-sonnet-4"
              disabled={!canManage || form.allowAllRoutes}
              bind:values={form.allowedRoutes}
              onvalueschange={() => touch()}
            />
          {/snippet}
        </FormField>
        {#if formProject}
          <FormField
            label="Route groups"
            error={errors.allowedRouteGroups}
            hint={form.allowAllRoutes
              ? 'Disabled while all routes in scope are allowed.'
              : 'Grants access in addition to selected routes.'}
          >
            {#snippet control(attributes)}
              {#key formProject}
                <EntityPicker
                  {...attributes}
                  multiple
                  allowCustom
                  source={routeGroupOptions(formProject)}
                  emptyLabel="Search route groups…"
                  placeholder="Search route groups…"
                  manualLabel="Enter route group names"
                  manualPlaceholder="checkout-tier-1"
                  disabled={!canManage || form.allowAllRoutes}
                  bind:value={form.allowedRouteGroups}
                  onchange={() => touch()}
                />
              {/key}
            {/snippet}
          </FormField>
        {/if}
      </div>
    </section>

    <section aria-labelledby="limits-heading">
      <div class="section-heading">
        <h2 id="limits-heading">Budgets &amp; Limits</h2>
        {#if form.enforcementMode === 'soft'}
          <StatusBadge label="Soft cap" tone="warning" />
        {/if}
      </div>
      <ApiKeyRateFields bind:form {errors} {canManage} {groups} {matchingGroups} {orgGuardrails} isCreate={!editing} />
      <Advanced label="Templates, scoped limits & alerts" defer={false}>
        {#snippet badge()}
          {#if scopedAndAlertsCount > 0}
            <StatusBadge label={`${scopedAndAlertsCount} configured`} />
          {/if}
        {/snippet}
        {#if formProject}
          <FormField
            label="Limit template"
            full
            error={errors.limitTemplate}
            hint="Stricter of template or inline limit applies."
          >
            {#snippet control(attributes)}
              {#key formProject}
                <EntityPicker
                  {...attributes}
                  source={limitTemplateOptions(formProject)}
                  emptyLabel="Choose a limit template"
                  allowCustom
                  disabled={!canManage}
                  manualLabel="Enter template name"
                  manualPlaceholder="Template name"
                  bind:value={form.limitTemplate}
                  onchange={() => touch()}
                />
              {/key}
            {/snippet}
          </FormField>
        {:else}
          <InputField
            label="Limit template"
            full
            bind:value={form.limitTemplate}
            error={errors.limitTemplate}
            maxlength={100}
            disabled={!canManage}
            hint="Stricter of template or inline limit applies."
          />
        {/if}
        <NamedLimitFields
          kind="route"
          bind:form={form.routeLimits}
          rowErrors={routeLimitRowErrors}
          disabled={!canManage}
          onchange={() => {
            routeLimitRowErrors = {};
            touch();
          }}
        />
        <NamedLimitFields
          kind="model"
          bind:form={form.modelLimits}
          rowErrors={modelLimitRowErrors}
          disabled={!canManage}
          onchange={() => {
            modelLimitRowErrors = {};
            touch();
          }}
        />
        {#if alerts.canRead}
          <InlineThresholdAlerts controller={alerts} busy={Boolean(busy)} />
        {/if}
      </Advanced>
      {#if budget && services.limitsEnforced}
        <ApiKeySpendingFields
          {budget}
          budgetDuration={editing?.budget_duration}
          spendResetAt={editing?.spend_reset_at}
          modelLimitNames={modelLimitNames ?? Object.keys(editing?.model_limits ?? {})}
          canReset={Boolean(editing && canManage && canResetSpend && onResetSpend)}
          resetting={busy === 'reset-spend'}
          {onResetSpend}
        />
      {/if}
    </section>
    {#if errors.advanced}
      <FormErrorSummary message={errors.advanced} />
    {/if}
    <ApiKeyScopeFields bind:form {errors} {canManage} projectId={formProject ?? ''} {orgGuardrails} {toggle} {touch} />
    {#if routingOverride}
      {@render routingOverride()}
    {/if}
  </fieldset>
  <ApiKeyOverlaps overlaps={overlaps ?? []} />
  {#if canManage || !editing}<div class="form-actions is-sticky">
      <Button disabled={Boolean(busy)} onclick={onCancel}>Cancel</Button>
      <Button
        variant="primary"
        type="submit"
        disabled={!canManage || Boolean(busy)}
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
    grid-template-columns: minmax(0, 1fr);
    max-width: 66rem;
    gap: 1.5rem;
    margin-top: 1.5rem;
    padding: var(--pad-card);
  }

  .fields {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    min-width: 0;
    gap: 1.25rem;
  }

  .form-grid {
    grid-template-columns: repeat(auto-fit, minmax(min(16rem, 100%), 1fr));
  }

  .routes-header {
    justify-content: space-between;
  }

  .route-pickers {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .route-pickers.is-single {
    grid-template-columns: 1fr;
  }

  @media (max-width: 48rem) {
    .route-pickers {
      grid-template-columns: 1fr;
    }
  }

  .fields > section {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    min-width: 0;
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
