<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import { budgetGroupOptions } from '#lib/domain/budget-groups/budgetGroupOptions.js';
  import { organizationOptions } from '#lib/domain/organizations/organizationOptions.js';
  import { projectOptions } from '#lib/domain/projects/projectOptions.js';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    createIncrease,
    listIncreases,
    revokeIncrease,
    type BudgetIncrease,
    type IncreaseInput
  } from './api';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import {
    increaseDraft,
    increaseServerFields,
    validateIncrease,
    type IncreaseField
  } from './increaseDraft';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import BudgetIncreaseForm from './BudgetIncreaseForm.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import { budgetIncreaseKeys } from './budgetIncreaseKeys';
  import { budgetWindowLabels } from './increaseDraft';
  import BudgetIncreaseRequests from './BudgetIncreaseRequests.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  const access = useRole();
  const client = useQueryClient();
  let before = $state<string | undefined>();
  const query = createQuery(() => ({
    queryKey: budgetIncreaseKeys.page(before),
    queryFn: ({ signal }) => listIncreases(before, signal),
    placeholderData: keepPreviousData
  }));
  const canCreate = $derived(access.allows('POST /api/v1/budget-increases'));
  const canInstall = $derived(
    access.allows('PUT /api/v1/budgets/installation')
  );
  // The server also requires the caller to manage the named organization.
  const canOrganize = $derived(
    access.allows('PATCH /api/v1/organizations/{organization_id}')
  );
  let draft = $state(increaseDraft());
  const targetPicker = $derived<{ source: EntitySource; label: string } | null>(
    draft.kind === 'budget_group'
      ? { source: budgetGroupOptions, label: 'Budget group' }
      : draft.kind === 'organization'
        ? { source: organizationOptions, label: 'Organization' }
        : draft.kind === 'project' ||
            draft.kind === 'project_end_user' ||
            draft.kind === 'attribution'
          ? { source: projectOptions, label: 'Project' }
          : null
  );
  let creating = $state(false);
  let submitted = $state<IncreaseInput | null>(null);
  const kinds: { value: IncreaseInput['target']['kind']; label: string }[] = [
    { value: 'api_key', label: 'API key' },
    { value: 'budget_group', label: 'Budget group' },
    { value: 'project', label: 'Project' },
    { value: 'key_route', label: 'API key and route' },
    { value: 'key_end_user', label: 'API key and end user' },
    { value: 'project_end_user', label: 'Project and end user' },
    { value: 'attribution', label: 'Project attribution' }
  ];
  const increases = useMutation<IncreaseField>();
  const revokes = useAction();
  const busy = $derived(increases.busy || revokes.busy);
  const problem = $derived(increases.error || revokes.error);
  usePrincipalLifetime(() => {
    reset();
    draft = increaseDraft();
    before = undefined;
  });
  function reset() {
    submitted = null;
    increases.reset();
  }
  async function submit(
    event: SubmitEvent & { currentTarget: HTMLFormElement }
  ) {
    event.preventDefault();
    const form = event.currentTarget;
    if (busy || !canCreate) return;
    if (!submitted) {
      const checked = validateIncrease(
        $state.snapshot(draft),
        holdsIncompleteDateTime(form)
      );
      if (!increases.check(checked)) return focusFormError(form);
      submitted = checked.value;
    }
    const accepted = await increases.submit(
      submitted,
      (input, requestId) => createIncrease(input, requestId),
      async (result) => {
        creating = false;
        notify(`Increase granted until ${formatDate(result.expires_at)}`);
        reset();
        draft = increaseDraft();
        await client.invalidateQueries(
          { queryKey: budgetIncreaseKeys.root },
          { throwOnError: true }
        );
      },
      {
        failure: (cause, stage) =>
          (stage === 'accept'
            ? 'Increase recorded, but refreshing the view failed: '
            : '') + errorMessage(cause),
        serverFields: increaseServerFields
      }
    );
    if (!accepted) await focusFormError(form);
  }
  async function revoke(item: BudgetIncrease) {
    if (busy) return;
    if (
      !(await confirmAction({
        title: 'Revoke this increase?',
        body: 'The raised limit ends now instead of at its expiry.',
        confirmLabel: 'Revoke increase',
        danger: true
      }))
    )
      return;
    await revokes.run(
      () => revokeIncrease(item),
      async () => {
        notify('Increase revoked');
        await client.invalidateQueries(
          { queryKey: budgetIncreaseKeys.root },
          { throwOnError: true }
        );
      },
      {
        failure: (cause, stage) =>
          (stage === 'accept'
            ? 'Increase revoked, but refreshing the view failed: '
            : '') + errorMessage(cause)
      }
    );
  }
</script>

<PageTitle title="Budget increases" />
<div class="toolbar">
  <p class="lede">
    A temporary increase raises a budget cap until it expires or the budget
    window ends. Every other budget still applies.
  </p>
  {#if canCreate}<div class="page-actions">
      <button
        class="button button-primary"
        type="button"
        onclick={() => {
          increases.dismiss();
          creating = true;
        }}
      >
        New increase
      </button>
    </div>{/if}
</div>
{#if problem && !creating}<Callout tone="danger">{problem}</Callout>{/if}
{#if canCreate && creating}
  <Dialog
    title="New budget increase"
    placement="side"
    onClose={() => (creating = false)}
  >
    {#snippet children(close)}
      <div class="dialog-body">
        {#if problem}<Callout tone="danger">{problem}</Callout>{/if}
        <BudgetIncreaseForm
          bind:draft
          errors={increases.fieldErrors}
          {busy}
          {submitted}
          {canOrganize}
          {canInstall}
          {targetPicker}
          {kinds}
          onSubmit={submit}
          onReset={reset}
          onCancel={close}
        />
      </div>
    {/snippet}
  </Dialog>
{/if}
<QueryView
  {query}
  loading="Loading increases…"
  errorTitle="Increases could not be loaded"
  updating={query.isPlaceholderData}
  emptyWhen={!query.data?.items.length && !before && !query.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState title="No budget increases">
      Increases you grant show up here until they expire.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Budget increases" busy={query.isPlaceholderData}>
    <table class="data-table">
      <thead>
        <tr>
          <th scope="col">Applies to</th><th scope="col">Amount</th><th
            scope="col"
          >
            Reason
          </th><th scope="col">Status</th><th scope="col">Granted</th><th
            scope="col"
          >
            <span class="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {#each query.data?.items ?? [] as item (item.id)}
          {@const expired = new Date(item.expires_at).getTime() <= Date.now()}
          <tr>
            <td>
              <strong>
                {kinds.find((choice) => choice.value === item.target.kind)
                  ?.label ?? stateTitle(item.target.kind)}
              </strong>
              <span class="muted">
                {budgetWindowLabels[item.window_kind]} window
              </span>
              {#if item.target.id}<code class="mono">
                  {item.target.id}
                </code>{/if}{#if item.target.route}<code class="mono">
                  {item.target.route}
                </code>{/if}{#if item.target.label}<code class="mono">
                  {item.target.label}={item.target.value}
                </code>{/if}
            </td>
            <td>+${item.amount}</td>
            <td>{item.reason}</td>
            <td>
              {#if item.revoked_at}<StatusBadge
                  label="Revoked"
                  tone="neutral"
                />{:else if expired}<StatusBadge
                  label="Expired"
                  tone="neutral"
                />{:else}<StatusBadge
                  label={`Until ${formatDate(item.expires_at)}`}
                  tone="success"
                />{/if}
            </td>
            <td>
              {formatDate(item.created_at)}<span class="muted">
                {item.created_by}
              </span>
            </td>
            <td>
              {#if !item.revoked_at && !expired && canCreate && (item.target.kind !== 'installation' || canInstall)}<button
                  type="button"
                  class="text-button danger"
                  disabled={busy || query.isPlaceholderData}
                  onclick={() => revoke(item)}
                >
                  Revoke
                </button>{/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
  <div class="list-pager">
    {#if before}<button
        type="button"
        class="button button-secondary"
        disabled={query.isPlaceholderData}
        onclick={() => {
          before = undefined;
        }}
      >
        Newest
      </button>{/if}{#if query.data?.next_cursor}<button
        type="button"
        class="button button-secondary"
        disabled={query.isPlaceholderData}
        onclick={() => {
          before = query.data?.next_cursor ?? undefined;
        }}
      >
        Older
      </button>{/if}
  </div>
</QueryView>

<BudgetIncreaseRequests />

<style>
  .dialog-body {
    display: grid;
    gap: var(--space);
  }
  td code,
  .muted {
    display: block;
    overflow-wrap: anywhere;
  }
  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
