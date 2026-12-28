<script lang="ts">
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import {
    apiKeyLookup,
    budgetGroupLookup,
    organizationLookup,
    projectLookup,
    userLookup,
    type EntityLookup
  } from '#lib/domain/entityLookup.svelte.js';
  import { apiKeyOptions, budgetGroupOptions, organizationOptions, projectOptions } from '#lib/domain/options.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { formatDate, shortDigest, stateTitle } from '#lib/format.js';
  import type { EntityKind } from '#lib/navigation/entityLinks.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { createIncrease, listIncreases, revokeIncrease, type BudgetIncrease, type IncreaseInput } from './api';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { increaseDraft, increaseServerFields, validateIncrease, type IncreaseField } from './increaseDraft';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import BudgetIncreaseForm from './BudgetIncreaseForm.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import { budgetIncreaseKeys } from './api';
  import { budgetWindowLabels } from './increaseDraft';
  import BudgetIncreaseRequests from './BudgetIncreaseRequests.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  const access = useRole();
  const client = useQueryClient();
  const pagination = $state(emptyCursorHistory());
  const query = createQuery(() => ({
    queryKey: budgetIncreaseKeys.page(pagination.cursor),
    queryFn: ({ signal }) => listIncreases(pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const projects = projectLookup(() =>
    Boolean(
      query.data?.items.some(
        (item) =>
          item.target.kind === 'project' ||
          item.target.kind === 'project_end_user' ||
          item.target.kind === 'attribution'
      )
    )
  );
  const apiKeys = apiKeyLookup(() =>
    Boolean(
      query.data?.items.some(
        (item) =>
          item.target.kind === 'api_key' || item.target.kind === 'key_route' || item.target.kind === 'key_end_user'
      )
    )
  );
  const budgetGroups = budgetGroupLookup(() =>
    Boolean(query.data?.items.some((item) => item.target.kind === 'budget_group'))
  );
  const organizations = organizationLookup(() =>
    Boolean(query.data?.items.some((item) => item.target.kind === 'organization'))
  );
  const users = userLookup(() => Boolean(query.data?.items.length));

  function targetSpec(kind: BudgetIncrease['target']['kind']): {
    kind: EntityKind | null;
    lookup?: EntityLookup;
    copyKind: string;
  } {
    switch (kind) {
      case 'project':
      case 'project_end_user':
      case 'attribution':
        return { kind: 'project', lookup: projects, copyKind: 'project' };
      case 'api_key':
      case 'key_route':
      case 'key_end_user':
        return { kind: 'api_key', lookup: apiKeys, copyKind: 'API key' };
      case 'budget_group':
        return { kind: 'budget_group', lookup: budgetGroups, copyKind: 'budget group' };
      case 'organization':
        return { kind: null, lookup: organizations, copyKind: 'organization' };
      case 'guardrail':
        return { kind: 'guardrail', copyKind: 'guardrail' };
      default:
        return { kind: null, copyKind: 'target' };
    }
  }
  const empty = $derived(!query.data?.items.length && pagination.history.length === 0 && !query.isPlaceholderData);
  const canCreate = $derived(access.allows('POST /api/v1/budget-increases'));
  const canInstall = $derived(access.allows('PUT /api/v1/budgets/installation'));
  // The server also requires the caller to manage the named organization.
  const canOrganize = $derived(access.allows('PATCH /api/v1/organizations/{organization_id}'));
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
            ? { source: apiKeyOptions, label: 'API key ID' }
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

{#if canCreate}
  <div class="toolbar">
    <div class="page-actions">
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
    </div>
  </div>
{/if}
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
          {kinds}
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
    {@const target = targetSpec(item.target.kind)}
    {@const targetName = item.target.id ? target.lookup?.name(item.target.id) : undefined}
    <td>
      <strong>
        {kinds.find((choice) => choice.value === item.target.kind)?.label ?? stateTitle(item.target.kind)}
      </strong>
      <span class="muted">
        {budgetWindowLabels[item.window_kind]} window
      </span>
      {#if item.target.id}
        <span class="target-detail">
          <EntityLink
            kind={target.kind}
            id={item.target.id}
            label={targetName ?? item.target.id}
            mono={!targetName}
            copy
            copyAriaLabel={`Copy ${target.copyKind} ID ${item.target.id}`}
          />
        </span>
      {/if}{#if item.target.route}
        <span class="target-meta">
          Route <code class="mono">{item.target.route}</code>
        </span>
      {/if}{#if item.target.end_user_digest}
        <span class="target-meta">
          End user
          <TruncatedValue
            value={item.target.end_user_digest}
            display={shortDigest(item.target.end_user_digest)}
            label="End user digest"
            mono
          />
        </span>
      {/if}{#if item.target.label}<code class="mono">
          {item.target.label}={item.target.value}
        </code>{/if}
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
        <EntityName id={item.created_by} lookup={users} inline />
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

<BudgetIncreaseRequests />

<style>
  td > code,
  .muted,
  .target-detail,
  .target-meta {
    display: block;
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
  .target-meta {
    color: var(--foreground-muted);
  }
  .target-meta code {
    color: var(--foreground);
  }
</style>
