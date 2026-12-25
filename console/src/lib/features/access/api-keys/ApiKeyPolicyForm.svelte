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
  import Button from '#lib/components/Button.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  const services = useServiceCapabilities();
  import { focusFormError, focusErrorSummary } from '#lib/editing/focusError.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { routeQueries } from '#lib/domain/routes/api.js';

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
    onSubmit: (result: ApiKeyPolicyResult) => boolean | Promise<boolean>;
    onSaved: () => void;
    onCancel: () => void;
    onResetSpend?: (model?: string) => void | Promise<void>;
    canResetSpend?: boolean;
    errors: FieldErrors<PolicyField>;
  } = $props();

  const canManage = $derived(permissionToManage && !editing?.workload_issuer_id);

  let form = $state(createApiKeyFormState());
  let dirty = $state(false);
  let editRevision = 0;
  let initialized = $state(false);
  const routes = createQuery(routeQueries.all);
  const groups = createQuery(budgetGroupQueries.all);

  const formProject = $derived(editing ? (editing.project_id ?? null) : form.projectId || null);
  const matchingGroups = $derived((groups.data ?? []).filter((group) => group.project_id === formProject));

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

  guardUnsavedChanges(() => dirty);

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

    const result = compileApiKeyPolicy(
      form,
      editing ? { kind: 'update', key: editing } : { kind: 'create' },
      holdsIncompleteDateTime(formElement)
    );
    const submittedRevision = editRevision;
    const saved = await onSubmit(result);
    if (saved && editRevision === submittedRevision) {
      dirty = false;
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
{#if submitError}<div class="inline-problem" role="alert" tabindex="-1" data-error-summary use:focusErrorSummary>
    {submitError}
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
      <h2 id="limits-heading">Limits (optional)</h2>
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
    </section>
    <Advanced label="Advanced access & limits" defer={false}>
      <FormErrorSummary message={errors.advanced} />
      <ApiKeyScopeFields bind:form {errors} {canManage} {toggle} {touch} />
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

  .fields > section + section {
    padding-top: 1.25rem;
    border-top: 1px solid var(--border-hairline);
  }

  .form-actions {
    justify-content: flex-end;
  }
</style>
