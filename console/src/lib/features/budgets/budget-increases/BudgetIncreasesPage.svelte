<script lang="ts">
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import type { Path } from '$app/types';
  import { SvelteURLSearchParams } from 'svelte/reactivity';
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import { apiKeyLookup, projectLookup, type EntityLookup } from '#lib/domain/entityLookup.svelte.js';
  import { apiKeyOptions, budgetGroupOptions, organizationOptions, projectOptions } from '#lib/domain/options.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    budgetIncreaseKeys,
    createIncrease,
    listIncreaseRequests,
    listIncreases,
    revokeIncrease,
    type BudgetIncrease,
    type IncreaseInput
  } from './api';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import {
    budgetWindowLabels,
    increaseDraft,
    increaseServerFields,
    validateIncrease,
    type IncreaseField
  } from './increaseDraft';
  import { truncateDigest } from './targetPickers';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import BudgetIncreaseForm from './BudgetIncreaseForm.svelte';
  import BudgetIncreaseRequests from './BudgetIncreaseRequests.svelte';
  import Button from '#lib/components/Button.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';

  type BudgetIncreasesView = 'requests' | 'grants';

  function parseView(value: string | null): BudgetIncreasesView | null {
    return value === 'requests' || value === 'grants' ? value : null;
  }

  const access = useRole();
  const client = useQueryClient();
  const projects = projectLookup();
  const apiKeys = apiKeyLookup();

  const canCreate = $derived(access.allows('POST /api/v1/budget-increases'));
  const canRequest = $derived(access.allows('POST /api/v1/budget-increase-requests'));
  const canReview = $derived(access.allows('POST /api/v1/budget-increase-requests/{request_id}/approve'));
  const canInstall = $derived(access.allows('PUT /api/v1/budgets/installation'));
  // The server also requires the caller to manage the named organization.
  const canOrganize = $derived(access.allows('PATCH /api/v1/organizations/{organization_id}'));

  const requestsSummaryQuery = createQuery(() => ({
    queryKey: budgetIncreaseKeys.requestPage(undefined),
    queryFn: ({ signal }) => listIncreaseRequests(undefined, signal),
    placeholderData: keepPreviousData
  }));
  const pendingCount = $derived(
    (requestsSummaryQuery.data?.items ?? []).filter((item) => item.status === 'pending').length
  );

  const urlView = $derived(parseView(page.url.searchParams.get('view')));
  let selectedView = $state<BudgetIncreasesView | null>(null);
  let lastUrlView: BudgetIncreasesView | null = null;
  $effect(() => {
    if (urlView !== lastUrlView) {
      lastUrlView = urlView;
      selectedView = null;
    }
  });

  const defaultView = $derived<BudgetIncreasesView>(
    !canCreate || (canReview && pendingCount > 0) ? 'requests' : 'grants'
  );
  const activeView = $derived<BudgetIncreasesView>(selectedView ?? urlView ?? defaultView);

  const viewItems = $derived([
    {
      value: 'requests',
      label: 'Approval requests',
      ...(pendingCount > 0
        ? {
            badge: pendingCount,
            badgeTone: 'warning' as const,
            badgeSrLabel: pendingCount === 1 ? 'pending request' : 'pending requests'
          }
        : {})
    },
    { value: 'grants', label: 'Direct grants' }
  ]);

  function selectView(next: string) {
    if (next !== 'requests' && next !== 'grants') return;
    selectedView = next;
    const params = new SvelteURLSearchParams([...page.url.searchParams]);
    params.set('view', next);
    void goto(resolve(`budgets/increases?${params.toString()}` as Path), { replace: true, reset: false });
  }

  const pagination = $state(emptyCursorHistory());
  const query = createQuery(() => ({
    queryKey: budgetIncreaseKeys.page(pagination.cursor),
    queryFn: ({ signal }) => listIncreases(pagination.cursor, signal),
    placeholderData: keepPreviousData,
    enabled: activeView === 'grants',
    notifyOnChangeProps: 'all'
  }));
  const empty = $derived(!query.data?.items.length && pagination.history.length === 0 && !query.isPlaceholderData);

  let draft = $state(increaseDraft());
  let baseline = $state.raw(increaseDraft());
  const dirty = $derived(hasChanges(baseline, $state.snapshot(draft)));
  const targetPicker = $derived<{ source: EntitySource; label: string } | null>(
    draft.kind === 'budget_group'
      ? { source: budgetGroupOptions, label: 'Budget group' }
      : draft.kind === 'organization'
        ? { source: organizationOptions, label: 'Organization' }
        : draft.kind === 'project' || draft.kind === 'project_end_user' || draft.kind === 'attribution'
          ? { source: projectOptions, label: 'Project' }
          : draft.kind === 'api_key' || draft.kind === 'key_route' || draft.kind === 'key_end_user'
            ? { source: apiKeyOptions, label: 'API key' }
            : null
  );
  let creating = $state(false);
  let requesting = $state(false);
  let submitted = $state<IncreaseInput | null>(null);

  const boundaryLabels: Partial<Record<IncreaseInput['target']['kind'], string>> = {
    api_key: 'API key',
    budget_group: 'Budget group',
    project: 'Project',
    organization: 'Organization',
    installation: 'Installation',
    key_route: 'API key and route',
    key_end_user: 'API key and end user',
    project_end_user: 'Project and end user',
    attribution: 'Project attribution'
  };

  function targetLookup(kind: BudgetIncrease['target']['kind']): EntityLookup | undefined {
    if (kind === 'api_key' || kind === 'key_route' || kind === 'key_end_user') return apiKeys;
    if (kind === 'project' || kind === 'project_end_user' || kind === 'attribution') return projects;
    return undefined;
  }

  const increases = useMutation<IncreaseField>();
  const revokes = useAction();
  const busy = $derived(increases.busy || revokes.busy);
  const problem = $derived(increases.error || revokes.error);
  function reset() {
    submitted = null;
    increases.reset();
  }
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (busy || !canCreate) return;
    if (!submitted) {
      const checked = validateIncrease($state.snapshot(draft), holdsIncompleteDateTime(form));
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
        await client.invalidateQueries({ queryKey: budgetIncreaseKeys.root }, { throwOnError: true });
      },
      { acceptPrefix: 'Increase recorded, but refreshing the view failed:', serverFields: increaseServerFields }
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
        await client.invalidateQueries({ queryKey: budgetIncreaseKeys.root }, { throwOnError: true });
      },
      { key: item.id, acceptPrefix: 'Increase revoked, but refreshing the view failed:' }
    );
  }
</script>

<div class="toolbar">
  <SegmentedRadioGroup
    label="Budget increase workflow"
    name="budget-increases-view"
    value={activeView}
    items={viewItems}
    hideLabel
    onChange={selectView}
  />
  <div class="page-actions">
    {#if activeView === 'grants' && canCreate}
      <Button
        variant="primary"
        onclick={() => {
          increases.dismiss();
          baseline = $state.snapshot(draft);
          creating = true;
        }}
      >
        New increase
      </Button>
    {:else if activeView === 'requests' && canRequest}
      <Button
        variant="primary"
        onclick={() => {
          requesting = true;
        }}
      >
        Request increase
      </Button>
    {/if}
  </div>
</div>

{#if activeView === 'requests'}
  <BudgetIncreaseRequests embedded bind:creating={requesting} />
{:else}
  {#if problem && !creating}<FormErrorSummary message={problem} />{/if}
  {#if canCreate && creating}
    <FormDialog title="New budget increase" placement="side" {dirty} {busy} onClose={() => (creating = false)}>
      {#snippet children(close)}
        <div class="dialog-body stack">
          <FormErrorSummary message={problem} />
          <BudgetIncreaseForm
            bind:draft
            errors={increases.fieldErrors}
            {busy}
            {submitted}
            {canOrganize}
            {canInstall}
            {targetPicker}
            onSubmit={submit}
            onReset={reset}
            onCancel={close}
          />
        </div>
      {/snippet}
    </FormDialog>
  {/if}
  {#snippet emptyAction()}
    {#if canCreate}
      <Button
        variant="primary"
        onclick={() => {
          increases.dismiss();
          baseline = $state.snapshot(draft);
          creating = true;
        }}
      >
        New increase
      </Button>
    {/if}
  {/snippet}
  <QueryTable
    {query}
    rows={query.data?.items}
    key={(item) => item.id}
    label="Budget increases"
    loading="Loading increases…"
    columns={['Applies to', 'Amount', 'Reason', 'Status', 'Granted', { label: 'Actions', hidden: true }]}
    emptyTitle="No budget increases"
    emptyText="Grant a temporary budget increase to raise a daily, weekly, or monthly spend cap."
    {emptyAction}
    emptyWhen={empty}
    pages={empty ? undefined : { state: pagination, next: query.data?.next_cursor, label: 'Budget increase pages' }}
    errorTitle="Increases could not be loaded"
    busy={query.isPlaceholderData}
  >
    {#snippet row(item)}
      {@const expired = new Date(item.expires_at).getTime() <= Date.now()}
      {@const kindLabel = boundaryLabels[item.target.kind] ?? stateTitle(item.target.kind)}
      <td>
        {#if item.target.id}
          <EntityName id={item.target.id} lookup={targetLookup(item.target.kind)} />
          <span class="muted">
            {kindLabel} · {budgetWindowLabels[item.window_kind]} window
          </span>
        {:else}
          <strong>{kindLabel}</strong>
          <span class="muted">
            {budgetWindowLabels[item.window_kind]} window
          </span>
        {/if}
        {#if item.target.route}<code class="mono">{item.target.route}</code>{/if}
        {#if item.target.end_user_digest}<code class="mono">{truncateDigest(item.target.end_user_digest)}</code>{/if}
        {#if item.target.label}<code class="mono">{item.target.label}={item.target.value}</code>{/if}
      </td>
      <td>+${item.amount}</td>
      <td>{item.reason}</td>
      <td>
        {#if item.revoked_at}<StatusBadge label="Revoked" tone="neutral" />{:else if expired}<StatusBadge
            label="Expired"
            tone="neutral"
          />{:else}<StatusBadge label={`Until ${formatDate(item.expires_at)}`} tone="success" />{/if}
      </td>
      <td>
        {formatDate(item.created_at)}<span class="muted">
          {item.created_by}
        </span>
      </td>
      <td>
        {#if !item.revoked_at && !expired && canCreate && (item.target.kind !== 'installation' || canInstall)}<Button
            busy={revokes.key === item.id}
            variant="danger"
            small
            disabled={busy || query.isPlaceholderData}
            srContext={`budget increase ${item.id}`}
            onclick={() => revoke(item)}
          >
            Revoke
          </Button>{/if}
      </td>
    {/snippet}
  </QueryTable>
{/if}

<style>
  td code,
  .muted {
    display: block;
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
</style>
