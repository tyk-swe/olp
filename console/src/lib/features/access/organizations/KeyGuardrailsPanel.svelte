<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import {
    getOrganizationKeyGuardrailsPolicy,
    organizationKeys,
    type KeyGuardrailsPolicy,
    type OrganizationKeyGuardrailsPolicy
  } from '#lib/domain/organizations/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import { errorMessage } from '#lib/management/http.js';
  import { projectKeys } from '#lib/domain/projects/api.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { putOrganizationKeyGuardrailsPolicy } from './api';
  import {
    hasActiveKeyGuardrails,
    keyGuardrailsDraft,
    keyGuardrailsPolicy,
    keyGuardrailsServerFields,
    validateKeyGuardrails,
    type KeyGuardrailsField
  } from './keyGuardrailsDraft';

  let { organizationId, editable = true }: { organizationId: string; editable?: boolean } = $props();

  const client = useQueryClient();
  const queryKey = $derived(organizationKeys.keyGuardrailsPolicy(organizationId));
  const query = createQuery(() => ({
    queryKey,
    enabled: Boolean(organizationId),
    queryFn: ({ signal }) => getOrganizationKeyGuardrailsPolicy(organizationId, signal)
  }));

  let draft = $state(keyGuardrailsDraft());
  let etag = $state('');
  let saved = $state.raw<KeyGuardrailsPolicy | null>(null);
  const action = useAction<KeyGuardrailsField>();
  const dirty = $derived(Boolean(etag) && editable && hasChanges(saved, keyGuardrailsPolicy(draft)));
  const active = $derived(hasActiveKeyGuardrails(saved));

  guardUnsavedChanges(() => dirty, { includeSearch: true });

  function load(value: OrganizationKeyGuardrailsPolicy) {
    draft = keyGuardrailsDraft(value.policy);
    etag = value.etag;
    saved = keyGuardrailsPolicy(draft);
  }

  $effect(() => {
    const latest = query.data;
    if (!latest || latest.etag === etag) return;
    if (!etag || !hasChanges(saved, keyGuardrailsPolicy(draft))) load(latest);
    else if (!hasChanges(saved, keyGuardrailsPolicy(keyGuardrailsDraft(latest.policy)))) etag = latest.etag;
  });

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy || !editable) return;
    const checked = validateKeyGuardrails(draft);
    if (!action.check(checked)) return focusFormError(form);

    const accepted = await action.run(
      async () => {
        const updated = await putOrganizationKeyGuardrailsPolicy(organizationId, etag, checked.value);
        client.setQueryData(queryKey, updated);
        load(updated);
        // The organization etag is shared with its name, members and budget.
        await client.invalidateQueries({ queryKey: projectKeys.root });
        return updated;
      },
      () => {
        notify('Organization key guardrails saved.');
      },
      { key: 'save', serverFields: keyGuardrailsServerFields }
    );
    if (!accepted) await focusFormError(form);
  }

  async function clearPolicy() {
    if (action.busy || !editable) return;
    const confirmed = await confirmAction({
      title: 'Clear organization key guardrails?',
      body: 'New and updated API keys in this organization will no longer enforce organization defaults or ceilings.',
      confirmLabel: 'Clear guardrails',
      danger: true
    });
    if (!confirmed) return;
    await action.run(
      async () => {
        const updated = await putOrganizationKeyGuardrailsPolicy(organizationId, etag, null);
        client.setQueryData(queryKey, updated);
        load(updated);
        await client.invalidateQueries({ queryKey: projectKeys.root });
        return updated;
      },
      () => {
        notify('Organization key guardrails cleared.');
      },
      { key: 'clear', serverFields: keyGuardrailsServerFields }
    );
  }
</script>

<section class="card stack-card" aria-labelledby="organization-key-guardrails">
  <div class="panel-header">
    <div>
      <h2 id="organization-key-guardrails">API key guardrails</h2>
      <p class="section-help">
        Enforce default limits, spend and rate ceilings, expiration, required attribution keys, and naming rules on all
        project-scoped admin API keys in this organization.
      </p>
    </div>
    <StatusBadge label={active ? 'Active' : 'Not configured'} tone={active ? 'accent' : 'neutral'} />
  </div>

  <QueryView {query} loading="Loading key guardrails…" failure={errorMessage(query.error)}>
    <FormErrorSummary message={action.error} />
    <form class="guardrails-form" onsubmit={submit} novalidate>
      <fieldset class="fields" disabled={!editable || action.busy}>
        <div class="field-group">
          <h3>Cost ceilings</h3>
          <div class="form-grid four-col">
            <InputField
              label="Max daily cost"
              inputmode="decimal"
              placeholder="50.00"
              bind:value={draft.daily_cost_limit}
              error={action.fieldErrors.daily_cost_limit}
            />
            <InputField
              label="Max weekly cost"
              inputmode="decimal"
              placeholder="250.00"
              bind:value={draft.weekly_cost_limit}
              error={action.fieldErrors.weekly_cost_limit}
            />
            <InputField
              label="Max monthly cost"
              inputmode="decimal"
              placeholder="1000.00"
              bind:value={draft.monthly_cost_limit}
              error={action.fieldErrors.monthly_cost_limit}
            />
            <InputField
              label="Max total cost"
              inputmode="decimal"
              placeholder="5000.00"
              bind:value={draft.total_cost_limit}
              error={action.fieldErrors.total_cost_limit}
            />
          </div>
        </div>

        <div class="field-group">
          <h3>Default cost limits</h3>
          <p class="section-help">Applied on key creation when optional cost limits are omitted.</p>
          <div class="form-grid four-col">
            <InputField
              label="Default daily cost"
              inputmode="decimal"
              placeholder="10.00"
              bind:value={draft.default_daily_cost_limit}
              error={action.fieldErrors.default_daily_cost_limit}
            />
            <InputField
              label="Default weekly cost"
              inputmode="decimal"
              placeholder="50.00"
              bind:value={draft.default_weekly_cost_limit}
              error={action.fieldErrors.default_weekly_cost_limit}
            />
            <InputField
              label="Default monthly cost"
              inputmode="decimal"
              placeholder="200.00"
              bind:value={draft.default_monthly_cost_limit}
              error={action.fieldErrors.default_monthly_cost_limit}
            />
            <InputField
              label="Default total cost"
              inputmode="decimal"
              placeholder="1000.00"
              bind:value={draft.default_total_cost_limit}
              error={action.fieldErrors.default_total_cost_limit}
            />
          </div>
        </div>

        <div class="field-group">
          <h3>Rate ceilings</h3>
          <div class="form-grid three-col">
            <InputField
              label="Max requests per minute"
              inputmode="numeric"
              placeholder="60"
              bind:value={draft.max_requests_per_minute}
              error={action.fieldErrors.max_requests_per_minute}
            />
            <InputField
              label="Max tokens per minute"
              inputmode="numeric"
              placeholder="100000"
              bind:value={draft.max_tokens_per_minute}
              error={action.fieldErrors.max_tokens_per_minute}
            />
            <InputField
              label="Max concurrent requests"
              inputmode="numeric"
              placeholder="10"
              bind:value={draft.max_concurrency}
              error={action.fieldErrors.max_concurrency}
            />
          </div>
        </div>

        <div class="field-group">
          <h3>Lifecycle &amp; governance</h3>
          <div class="form-grid two-col">
            <InputField
              label="Max expiry (days)"
              inputmode="numeric"
              placeholder="90"
              hint="1–3650 days. Also used as default expiry when omitted on create."
              bind:value={draft.max_expiry_days}
              error={action.fieldErrors.max_expiry_days}
            />
            <InputField
              label="Max rotation interval (days)"
              inputmode="numeric"
              placeholder="30"
              hint="1–3650 days."
              bind:value={draft.max_rotation_interval_days}
              error={action.fieldErrors.max_rotation_interval_days}
            />
            <InputField
              label="Required attribution keys"
              placeholder="cost_center, team"
              hint="Comma-separated keys (up to 8) required on every project key."
              bind:value={draft.required_attribution_keys}
              error={action.fieldErrors.required_attribution_keys}
            />
            <InputField
              label="Key name pattern (RE2 regex)"
              maxlength={256}
              placeholder="^svc-[a-z0-9-]+$"
              hint="Go RE2 regular expression, up to 256 characters."
              bind:value={draft.name_pattern}
              error={action.fieldErrors.name_pattern}
            />
          </div>
          <div class="checks">
            <CheckField
              label="Require key expiration"
              bind:checked={draft.require_expiry}
              disabled={!editable || action.busy}
            />
            <CheckField
              label="Forbid allow-all-routes keys"
              bind:checked={draft.forbid_allow_all_routes}
              disabled={!editable || action.busy}
            />
          </div>
        </div>
      </fieldset>

      {#if editable}
        <FormActions>
          {#if active}
            <Button
              variant="danger"
              type="button"
              disabled={action.busy}
              busy={action.key === 'clear'}
              onclick={clearPolicy}
            >
              Clear guardrails
            </Button>
          {/if}
          <Button variant="primary" type="submit" disabled={action.busy || !dirty} busy={action.key === 'save'}>
            Save guardrails
          </Button>
        </FormActions>
      {/if}
    </form>
  </QueryView>
</section>

<style>
  .panel-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 1rem;
    flex-wrap: wrap;
  }

  .panel-header h2 {
    margin: 0 0 0.25rem;
  }

  .guardrails-form,
  .fields,
  .field-group {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 1rem;
  }

  .field-group h3 {
    margin: 0;
    font-size: 0.95rem;
  }

  .four-col {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }

  .three-col {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .two-col {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .checks {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1.5rem;
  }

  @media (max-width: 60rem) {
    .four-col {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }

  @media (max-width: 48rem) {
    .four-col,
    .three-col,
    .two-col {
      grid-template-columns: 1fr;
    }
  }
</style>
