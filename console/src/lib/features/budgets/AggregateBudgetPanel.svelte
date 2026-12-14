<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { projectKeys } from '#lib/domain/projects/api.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { notify } from '#lib/components/toasts.svelte.js';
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
  import { costBasisLabels } from './limitForm';

  let {
    projectId,
    organizationId,
    editable = true
  }: { organizationId?: string; projectId?: string; editable?: boolean } = $props();
  const client = useQueryClient();
  const title = $derived(organizationId ? 'Organization budget' : projectId ? 'Project budget' : 'Installation budget');
  const budgetKey = $derived(aggregateBudgetKeys.detail(organizationId ?? projectId ?? 'installation'));
  const query = createQuery(() => ({
    queryKey: budgetKey,
    queryFn: ({ signal }) => getBudget(projectId, signal, organizationId)
  }));
  let draft = $state(aggregateBudgetDraft());
  let etag = $state('');
  let saved = $state.raw<BudgetPolicy | null>(null);
  const action = useAction<AggregateBudgetField>();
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
  }
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy || !editable) return;
    const checked = validateAggregateBudget(draft);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.run(
      () => putBudget(projectId, etag, checked.value, organizationId),
      async (value) => {
        client.setQueryData(budgetKey, value);
        load(value);
        if (projectId || organizationId) await client.invalidateQueries({ queryKey: projectKeys.root });
        notify(`${title} saved.`);
      },
      { serverFields: aggregateBudgetServerFields }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<section class="section" aria-label={title}>
  <h2>{title}</h2>
  <p class="section-help">
    Caps total inference spend, including shadow traffic and probes. Every applicable budget must allow a request.
    Subscription token allowances remain separate.
  </p>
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
      <fieldset disabled={action.busy || !editable}>
        <SelectField
          label="Budget basis"
          hint={(query.data?.usage as { cost_basis?: string }).cost_basis === 'charge'
            ? 'Enforced on consumer charge.'
            : 'Enforced on provider cost.'}
          options={costBasisLabels}
          bind:value={draft.cost_basis}
        />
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
      </fieldset>
      <p class="section-help">
        Blank limits remove the cap without resetting spend. Windows currently follow the installation budget time zone;
        weeks begin on Monday. Unpriced attempts accrue no USD; {query.data?.usage.unpriced_attempts ?? 0} this month.
      </p>
      <FormErrorSummary message={action.error} />

      <FormActions submit={editable ? `Save ${title.toLowerCase()}` : undefined} busy={action.busy}>
        <Button disabled={action.busy} onclick={reload}>Reload budget</Button>
      </FormActions>
    </form>
  </QueryView>
</section>

<style>
  section {
    border-top: 1px solid var(--border);
    padding-top: 1.5rem;
  }
  form {
    margin-top: var(--space);
  }
  fieldset {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    gap: 1rem;
  }
</style>
