<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { limitTemplateOptions } from '#lib/domain/options.js';
  import {
    getProjectLimitTemplates,
    listProjectEndUserPage,
    projectKeys,
    type ProjectEndUser
  } from '#lib/domain/projects/api.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { isSha256Hex, type FieldErrors } from '#lib/editing/validation.js';
  import LimitFields from '#lib/features/budgets/LimitFields.svelte';
  import {
    limitForm,
    limitErrors,
    limitsInput,
    type LimitForm,
    type LimitKey
  } from '#lib/features/budgets/limitForm.js';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import { validRouteSlug } from '#lib/routeIdentity.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { deleteProjectEndUser, putProjectEndUser, upsertProjectEndUser } from './api';

  let { projectId, editable = false }: { projectId: string; editable?: boolean } = $props();

  const queryClient = useQueryClient();
  const saveMutation = useMutation();
  const rowMutation = useMutation();
  const pagination = $state(emptyCursorHistory());

  let searchInput = $state('');
  let appliedSearch = $state('');
  let tierFilter = $state('');
  let statusFilter = $state<'' | 'active' | 'blocked'>('');

  const blockedParam = $derived(statusFilter === 'blocked' ? true : statusFilter === 'active' ? false : undefined);
  const filterKey = $derived(
    JSON.stringify({ cursor: pagination.cursor ?? '', q: appliedSearch, tier: tierFilter, status: statusFilter })
  );

  const endUsers = createQuery(() => ({
    queryKey: projectKeys.endUsers(projectId, filterKey),
    queryFn: ({ signal }) =>
      listProjectEndUserPage(
        projectId,
        { cursor: pagination.cursor, q: appliedSearch, limitTemplate: tierFilter, blocked: blockedParam },
        signal
      ),
    placeholderData: keepPreviousData
  }));

  const templatesQuery = createQuery(() => ({
    queryKey: projectKeys.limitTemplates(projectId),
    queryFn: ({ signal }) => getProjectLimitTemplates(projectId, signal)
  }));

  const templateNames = $derived(Object.keys(templatesQuery.data?.templates ?? {}).toSorted());
  const isEmpty = $derived(endUsers.data?.items.length === 0 && pagination.history.length === 0);
  const hasFilters = $derived(Boolean(appliedSearch || tierFilter || statusFilter));
  const locked = $derived(rowMutation.busy || endUsers.isPlaceholderData);

  let dialogOpen = $state(false);
  let editing = $state<ProjectEndUser | null>(null);
  let identifier = $state('');
  let limitTemplate = $state('');
  let customLimits = $state<LimitForm>(limitForm(undefined, ''));
  let blocked = $state(false);
  let formError = $state('');
  let revealLimits = $state(false);
  let customErrors = $state<FieldErrors<LimitKey>>({});
  let initialSnapshot = $state('');

  const currentSnapshot = $derived(JSON.stringify({ identifier, limitTemplate, customLimits, blocked }));
  const dialogDirty = $derived(dialogOpen && currentSnapshot !== initialSnapshot);

  const conflict = (cause: unknown) =>
    isEtagMismatch(cause) ? 'Someone else changed this end-user record. Reload and try again.' : errorMessage(cause);

  function resetPagination() {
    pagination.cursor = undefined;
    pagination.history = [];
  }

  function applySearch(event: SubmitEvent) {
    event.preventDefault();
    appliedSearch = searchInput.trim();
    resetPagination();
  }

  function clearFilters() {
    searchInput = '';
    appliedSearch = '';
    tierFilter = '';
    statusFilter = '';
    resetPagination();
  }

  function openAddDialog() {
    editing = null;
    identifier = '';
    limitTemplate = '';
    revealLimits = false;
    customErrors = {};
    customLimits = limitForm(undefined, '');
    blocked = false;
    formError = '';
    initialSnapshot = JSON.stringify({ identifier, limitTemplate, customLimits, blocked });
    saveMutation.dismiss();
    dialogOpen = true;
  }

  function openEditDialog(entry: ProjectEndUser) {
    editing = entry;
    identifier = entry.end_user_digest;
    limitTemplate = entry.limit_template ?? '';
    revealLimits = false;
    customErrors = {};
    customLimits = limitForm(entry.limits, '');
    blocked = entry.blocked;
    formError = '';
    initialSnapshot = JSON.stringify({ identifier, limitTemplate, customLimits, blocked });
    saveMutation.dismiss();
    dialogOpen = true;
  }

  function summarizeLimits(entry: ProjectEndUser): string {
    const l = entry.effective_limits;
    const parts: string[] = [];
    if (l.requests_per_minute != null) parts.push(`${l.requests_per_minute} RPM`);
    if (l.tokens_per_minute != null) parts.push(`${l.tokens_per_minute} TPM`);
    if (l.max_concurrency != null) parts.push(`${l.max_concurrency} conc.`);
    if (l.daily_cost_limit) parts.push(`$${l.daily_cost_limit}/d`);
    if (l.weekly_cost_limit) parts.push(`$${l.weekly_cost_limit}/w`);
    if (l.monthly_cost_limit) parts.push(`$${l.monthly_cost_limit}/mo`);
    if (l.total_cost_limit) parts.push(`$${l.total_cost_limit}/${l.budget_duration ?? 'lifetime'}`);
    if (l.enforcement_mode === 'throttle') parts.push('Throttle');
    if (l.enforcement_mode === 'soft') parts.push('Soft cap');
    if (l.rollover_overspend || l.rollover_unused_cap != null) parts.push('Rollover');
    return parts.length > 0 ? parts.join(' · ') : 'Project defaults';
  }

  async function submitDialog(event: SubmitEvent) {
    event.preventDefault();
    if (saveMutation.busy) return;
    formError = '';

    const trimmedTier = limitTemplate.trim();
    if (trimmedTier && !validRouteSlug(trimmedTier)) {
      formError = 'Enter a valid budget tier name.';
      return;
    }
    customErrors = limitErrors(customLimits);
    if (Object.values(customErrors).some(Boolean)) {
      revealLimits = true;
      await focusFormError(event.currentTarget as HTMLFormElement);
      return;
    }

    const payloadLimits = limitsInput(customLimits);
    const tierValue = trimmedTier || null;

    if (editing) {
      const target = editing;
      await saveMutation.submit(
        { digest: target.end_user_digest, etag: target.etag, tierValue, payloadLimits, blocked },
        (input, requestId) =>
          putProjectEndUser(
            projectId,
            input.digest,
            input.etag,
            { limit_template: input.tierValue, limits: input.payloadLimits, blocked: input.blocked },
            requestId
          ),
        async (_saved, current) => {
          await queryClient.invalidateQueries({ queryKey: projectKeys.endUsersRoot });
          if (!current()) return;
          dialogOpen = false;
          notify('End-user assignment saved');
        },
        { failure: conflict }
      );
      return;
    }

    const rawId = identifier.trim();
    if (!rawId) {
      formError = 'Enter an end-user ID or 64-character lowercase SHA-256 hash.';
      return;
    }
    const body = isSha256Hex(rawId)
      ? { end_user_digest: rawId, limit_template: tierValue, limits: payloadLimits, blocked }
      : { end_user_id: rawId, limit_template: tierValue, limits: payloadLimits, blocked };

    await saveMutation.submit(
      body,
      (input, requestId) => upsertProjectEndUser(projectId, input, requestId),
      async (_saved, current) => {
        await queryClient.invalidateQueries({ queryKey: projectKeys.endUsersRoot });
        if (!current()) return;
        dialogOpen = false;
        notify('End user saved');
      },
      { failure: conflict }
    );
  }

  async function toggleBlocked(entry: ProjectEndUser) {
    if (rowMutation.busy) return;
    const nextBlocked = !entry.blocked;
    await rowMutation.submit(
      { entry, nextBlocked },
      (input, requestId) =>
        putProjectEndUser(
          projectId,
          input.entry.end_user_digest,
          input.entry.etag,
          { limit_template: input.entry.limit_template, limits: input.entry.limits, blocked: input.nextBlocked },
          requestId
        ),
      async (_saved, current) => {
        await queryClient.invalidateQueries({ queryKey: projectKeys.endUsersRoot });
        if (!current()) return;
        notify(nextBlocked ? 'End user blocked' : 'End user unblocked');
      },
      { failure: conflict }
    );
  }

  async function remove(entry: ProjectEndUser) {
    if (rowMutation.busy) return;
    const confirmed = await confirmAction({
      title: 'Remove end-user assignment?',
      body: 'This end user will revert to the project default end-user policy and will no longer be blocked in this directory.',
      confirmLabel: 'Remove assignment',
      danger: true
    });
    if (!confirmed) return;
    await rowMutation.submit(
      entry,
      (input, requestId) => deleteProjectEndUser(projectId, input.end_user_digest, input.etag, requestId),
      async (_value, current) => {
        await queryClient.invalidateQueries({ queryKey: projectKeys.endUsersRoot });
        if (!current()) return;
        notify('End-user assignment removed');
      },
      { failure: conflict }
    );
  }
</script>

<section class="card stack-card" aria-labelledby="project-end-user-directory">
  <div class="header">
    <div>
      <h3 id="project-end-user-directory">End-user directory</h3>
      <p class="section-help">
        Assign end users to named budget tiers or block them before traffic arrives. Raw end-user IDs are hashed on the
        server and never stored.
      </p>
    </div>
    {#if editable}
      <Button variant="primary" onclick={openAddDialog}>Add end user</Button>
    {/if}
  </div>

  <form class="filter-bar" aria-label="Filter end users" onsubmit={applySearch}>
    <InputField
      label="Find end user"
      placeholder="Raw end-user ID or SHA-256 hash"
      bind:value={searchInput}
      spellcheck="false"
      autocomplete="off"
    />
    <SelectField
      label="Budget tier"
      value={tierFilter}
      options={[{ value: '', label: 'All tiers' }, ...templateNames.map((name) => ({ value: name, label: name }))]}
      onchange={(event) => {
        tierFilter = event.currentTarget.value;
        resetPagination();
      }}
    />
    <SelectField
      label="Status"
      value={statusFilter}
      options={[
        { value: '', label: 'All statuses' },
        { value: 'active', label: 'Active' },
        { value: 'blocked', label: 'Blocked' }
      ]}
      onchange={(event) => {
        statusFilter = event.currentTarget.value as '' | 'active' | 'blocked';
        resetPagination();
      }}
    />
    <div class="filter-actions">
      <Button type="submit">Search</Button>
      {#if hasFilters}
        <Button variant="quiet" onclick={clearFilters}>Clear</Button>
      {/if}
    </div>
  </form>

  <FormErrorSummary message={rowMutation.error} />

  <QueryTable
    query={endUsers}
    rows={endUsers.data?.items}
    key={(item) => item.end_user_digest}
    label="Project end users"
    loading="Loading end users…"
    errorTitle="End users didn’t load"
    retryLabel="Try again"
    busy={endUsers.isPlaceholderData}
    filtering={hasFilters}
    itemLabel={['end user', 'end users']}
    emptyWhen={isEmpty}
    emptyTitle={hasFilters ? 'No matching end users' : 'No end users assigned yet'}
    emptyText={hasFilters
      ? 'Try a different end-user ID, SHA-256 hash, tier, or status filter.'
      : 'Add an end user by raw ID or SHA-256 hash to assign a budget tier or block access.'}
    columns={editable
      ? ['End-user hash', 'Tier', 'Effective limits', 'Status', { label: 'Actions', hidden: true }]
      : ['End-user hash', 'Tier', 'Effective limits', 'Status']}
    pages={isEmpty ? undefined : { state: pagination, next: endUsers.data?.nextCursor, label: 'End-user pages' }}
  >
    {#snippet row(entry)}
      <td>
        <TruncatedValue
          value={entry.end_user_digest}
          display={`${entry.end_user_digest.slice(0, 12)}…${entry.end_user_digest.slice(-8)}`}
          label="Full end-user hash"
          mono
        />
      </td>
      <td>{entry.limit_template ?? 'Custom / default'}</td>
      <td>{summarizeLimits(entry)}</td>
      <td>
        <StatusBadge label={entry.blocked ? 'Blocked' : 'Active'} tone={entry.blocked ? 'danger' : 'neutral'} />
      </td>
      {#if editable}
        <td class="row-actions">
          <Button
            small
            variant="quiet"
            disabled={locked}
            srContext={entry.end_user_digest.slice(0, 12)}
            onclick={() => toggleBlocked(entry)}
          >
            {entry.blocked ? 'Unblock' : 'Block'}
          </Button>
          <Button
            small
            variant="quiet"
            disabled={locked}
            srContext={entry.end_user_digest.slice(0, 12)}
            onclick={() => openEditDialog(entry)}
          >
            Edit
          </Button>
          <Button
            small
            variant="danger"
            disabled={locked}
            srContext={entry.end_user_digest.slice(0, 12)}
            onclick={() => remove(entry)}
          >
            Remove
          </Button>
        </td>
      {/if}
    {/snippet}
  </QueryTable>
</section>

{#if dialogOpen}
  <FormDialog
    title={editing ? 'Edit end user' : 'Add end user'}
    dirty={dialogDirty}
    busy={saveMutation.busy}
    onClose={() => (dialogOpen = false)}
  >
    {#snippet children(close)}
      <form class="dialog-form stack" onsubmit={submitDialog}>
        {#if editing}
          <FormField label="End-user hash">
            {#snippet control()}
              <code class="digest-full">{editing?.end_user_digest}</code>
            {/snippet}
          </FormField>
        {:else}
          <p class="section-help">
            Before adding the first end user, configure an end-user identifier source on every serving key in this project.
            Requests without an identifier will be rejected.
          </p>
          <InputField
            label="End-user ID or SHA-256 hash"
            hint="Enter a raw customer ID (hashed server-side, never stored) or a 64-character lowercase SHA-256 hash."
            bind:value={identifier}
            data-autofocus
            required
            spellcheck="false"
            autocomplete="off"
            disabled={saveMutation.busy}
          />
        {/if}

        <FormField
          label="Budget tier"
          hint="Select a project limit template, or leave blank for custom/default limits."
        >
          {#snippet control(attributes)}
            {#key projectId}
              <EntityPicker
                {...attributes}
                source={limitTemplateOptions(projectId)}
                emptyLabel="No tier (custom or project defaults)"
                allowCustom
                disabled={saveMutation.busy}
                manualLabel="Enter template name"
                manualPlaceholder="Template name"
                bind:value={limitTemplate}
              />
            {/key}
          {/snippet}
        </FormField>

        <CheckField
          bind:checked={blocked}
          label="Block this end user (reject gateway requests with HTTP 403)"
          disabled={saveMutation.busy}
        />

        <Advanced label="Custom limit overrides" open={revealLimits}>
          <p class="section-help">Optional limits tighten the selected tier or override project defaults.</p>
          <fieldset disabled={saveMutation.busy}>
            <legend class="sr-only">Custom limit overrides</legend>
            <LimitFields
              allowInheritedBasis
              errors={customErrors}
              onchange={() => (customErrors = {})}
              bind:form={customLimits}
              prefix={`project-${projectId}-end-user-dialog`}
            />
          </fieldset>
        </Advanced>

        <FormErrorSummary message={formError || saveMutation.error} />

        <div class="form-actions">
          <Button onclick={close}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={saveMutation.busy} aria-busy={saveMutation.busy}>
            {saveMutation.busy ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </form>
    {/snippet}
  </FormDialog>
{/if}

<style>
  .header {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: flex-start;
    gap: var(--space);
  }

  .header h3 {
    margin: 0;
  }

  .filter-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: var(--space);
  }

  .filter-actions {
    display: flex;
    gap: var(--space-tight);
  }

  .digest-full {
    font-family: var(--font-mono);
    font-size: var(--text-caption);
    word-break: break-all;
  }

  .dialog-form .form-actions {
    justify-content: flex-end;
  }
</style>
