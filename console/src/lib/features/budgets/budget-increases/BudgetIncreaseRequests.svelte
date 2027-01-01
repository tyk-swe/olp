<script lang="ts">
  import EntityLink from '#lib/components/EntityLink.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { projectLookup, userLookup } from '#lib/domain/entityLookup.svelte.js';
  import { projectOptions } from '#lib/domain/projects/api.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { formatDate, stateTitle } from '#lib/format.js';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { normalizeDecimal, validated, type Validation } from '#lib/editing/validation.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    approveIncreaseRequest,
    budgetIncreaseKeys,
    createIncreaseRequest,
    declineIncreaseRequest,
    listIncreaseRequests,
    type BudgetIncreaseRequest,
    type IncreaseRequestInput
  } from './api';
  import { amountError, budgetWindowLabels } from './increaseDraft';

  type IncreaseRequestField = keyof IncreaseRequestInput;
  const increaseRequestServerFields: Readonly<Record<string, IncreaseRequestField>> = {
    project_id: 'project_id',
    window: 'window',
    amount: 'amount',
    reason: 'reason'
  };
  const increaseRequestDraft = (): IncreaseRequestInput => ({ project_id: '', window: 'day', amount: '', reason: '' });
  function validateIncreaseRequest(
    draft: IncreaseRequestInput
  ): Validation<IncreaseRequestInput, IncreaseRequestField> {
    const body = {
      project_id: draft.project_id.trim(),
      window: draft.window,
      amount: normalizeDecimal(draft.amount),
      reason: draft.reason.trim()
    };
    return validated(
      {
        project_id: body.project_id ? undefined : 'Choose a project.',
        amount: amountError(body.amount),
        reason: body.reason ? undefined : 'Supply a reason.'
      },
      () => body
    );
  }
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  const access = useRole();
  const client = useQueryClient();
  const pagination = $state(emptyCursorHistory());
  const query = createQuery(() => ({
    queryKey: budgetIncreaseKeys.requestPage(pagination.cursor),
    queryFn: ({ signal }) => listIncreaseRequests(pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const projects = projectLookup(() => Boolean(query.data?.items.length));
  const users = userLookup(() => Boolean(query.data?.items.length));
  const empty = $derived(!query.data?.items.length && pagination.history.length === 0 && !query.isPlaceholderData);
  const canRequest = $derived(access.allows('POST /api/v1/budget-increase-requests'));
  const canCreate = $derived(access.allows('POST /api/v1/budget-increases'));
  const canReview = $derived(access.allows('POST /api/v1/budget-increase-requests/{request_id}/approve'));
  let creating = $state(false);
  const draft = $state(increaseRequestDraft());
  let baseline = $state.raw(increaseRequestDraft());
  const dirty = $derived(hasChanges(baseline, $state.snapshot(draft)));
  const refresh = async () => {
    await client.invalidateQueries({ queryKey: budgetIncreaseKeys.requestsRoot });
    await client.invalidateQueries({ queryKey: budgetIncreaseKeys.root });
  };
  const create = useMutation<IncreaseRequestField>(refresh);
  const decide = useMutation(refresh);
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!canRequest) return;
    const checked = validateIncreaseRequest($state.snapshot(draft));
    if (!create.check(checked)) return focusFormError(form);
    const accepted = await create.submit(
      checked.value,
      (input, requestId) => createIncreaseRequest(input, requestId),
      async () => {
        creating = false;
        draft.amount = '';
        draft.reason = '';
        notify('Budget increase requested');
        await refresh();
      },
      { serverFields: increaseRequestServerFields }
    );
    if (!accepted) await focusFormError(form);
  }
  function openRequestDrawer() {
    baseline = $state.snapshot(draft);
    creating = true;
  }
  async function decideRequest(item: BudgetIncreaseRequest, decision: 'approve' | 'decline') {
    if (decide.busy) return;
    const target = projects.name(item.project_id) ?? item.project_id;
    const windowLabel = budgetWindowLabels[item.window_kind];
    const confirmed = await confirmAction(
      decision === 'approve'
        ? {
            title: 'Approve this budget increase?',
            body: `Approve +$${item.amount} (${windowLabel} window) for ${target}?`,
            confirmLabel: 'Approve increase'
          }
        : {
            title: 'Decline this budget increase?',
            body: `Decline +$${item.amount} (${windowLabel} window) for ${target}?`,
            confirmLabel: 'Decline request',
            danger: true
          }
    );
    if (!confirmed || decide.busy) return;
    await decide.submit(
      { item, decision },
      (input, requestId) =>
        input.decision === 'approve'
          ? approveIncreaseRequest(input.item, requestId)
          : declineIncreaseRequest(input.item, requestId),
      async () => {
        notify(decision === 'approve' ? 'Budget increase approved' : 'Budget increase request declined');
        await refresh();
      },
      { key: `${decision}:${item.id}` }
    );
  }
  const statusTone = (status: BudgetIncreaseRequest['status']) =>
    status === 'approved' ? 'success' : status === 'pending' ? 'warning' : 'neutral';
</script>

<section class="section">
  <div class="section-heading">
    <h2>Increase requests</h2>
    {#if canRequest}<div class="page-actions">
        <Button variant={canCreate ? 'secondary' : 'primary'} onclick={openRequestDrawer}>Request increase</Button>
      </div>{/if}
  </div>
  {#if !creating}<FormErrorSummary message={decide.error} />{/if}
  {#if canRequest && creating}
    <FormDialog
      title="Request a budget increase"
      placement="side"
      requiredLegend
      {dirty}
      busy={create.busy}
      onClose={() => (creating = false)}
    >
      {#snippet children(close)}
        <form class="stack" novalidate onsubmit={submit}>
          <FormErrorSummary message={create.error} />
          <fieldset disabled={create.busy}>
            <div class="form-grid">
              <FormField label="Project" error={create.fieldErrors.project_id} required>
                {#snippet control(attributes)}
                  <EntityPicker
                    {...attributes}
                    source={projectOptions}
                    bind:value={draft.project_id}
                    emptyLabel="Choose one"
                  />
                {/snippet}
              </FormField>
              <SelectField
                label="Budget window"
                error={create.fieldErrors.window}
                options={budgetWindowLabels}
                bind:value={draft.window}
              />
              <InputField
                label="Additional USD"
                error={create.fieldErrors.amount}
                bind:value={draft.amount}
                inputmode="decimal"
                required
              />
              <InputField
                label="Reason"
                error={create.fieldErrors.reason}
                required
                maxlength={256}
                bind:value={draft.reason}
              />
            </div>
          </fieldset>
          <div class="form-actions">
            <Button disabled={create.busy} onclick={close}>Cancel</Button>
            <Button variant="primary" busy={create.busy} type="submit">Request increase</Button>
          </div>
        </form>
      {/snippet}
    </FormDialog>
  {/if}
  {#snippet emptyAction()}
    {#if canRequest}
      <Button variant={canCreate ? 'secondary' : 'primary'} onclick={openRequestDrawer}>Request increase</Button>
    {/if}
  {/snippet}
  <QueryTable
    {query}
    rows={query.data?.items}
    key={(item) => item.id}
    label="Budget increase requests"
    loading="Loading requests…"
    columns={['Project', 'Amount', 'Reason', 'Status', 'Requested', { label: 'Actions', hidden: true }]}
    emptyTitle="No budget increase requests"
    emptyText="Pending and reviewed requests for temporary budget increases will appear here."
    {emptyAction}
    emptyWhen={empty}
    pages={empty
      ? undefined
      : { state: pagination, next: query.data?.next_cursor, label: 'Budget increase request pages' }}
    errorTitle="Requests could not be loaded"
    busy={query.isPlaceholderData}
  >
    {#snippet row(item)}
      {@const projectName = projects.name(item.project_id)}
      <td>
        <EntityLink
          kind="project"
          id={item.project_id}
          label={projectName ?? item.project_id}
          mono={!projectName}
          copy
          copyAriaLabel={`Copy project ID ${item.project_id}`}
        />
      </td>
      <td>
        +${item.amount}<span class="muted">
          {budgetWindowLabels[item.window_kind]} window on a ${item.base_cap}
          cap
        </span>
      </td>
      <td>{item.reason}</td>
      <td>
        <StatusBadge label={stateTitle(item.status)} tone={statusTone(item.status)} />
      </td>
      <td>
        {formatDate(item.created_at)}<span class="muted">
          <EntityName id={item.requested_by} lookup={users} inline />
        </span>
      </td>
      <td>
        {#if canReview && item.status === 'pending'}
          {#if item.requested_by !== access.user?.id}<Button
              busy={decide.key === `approve:${item.id}`}
              variant="quiet"
              small
              disabled={decide.busy || query.isPlaceholderData}
              srContext={`budget increase for ${projectName ?? item.project_id}`}
              onclick={() => decideRequest(item, 'approve')}
            >
              Approve
            </Button>{:else}<span class="muted"> Another reviewer must approve this </span>{/if}
          <Button
            busy={decide.key === `decline:${item.id}`}
            variant="danger"
            small
            disabled={decide.busy || query.isPlaceholderData}
            srContext={`budget increase for ${projectName ?? item.project_id}`}
            onclick={() => decideRequest(item, 'decline')}
          >
            Decline
          </Button>
        {/if}
      </td>
    {/snippet}
  </QueryTable>
</section>

<style>
  .muted {
    display: block;
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
</style>
