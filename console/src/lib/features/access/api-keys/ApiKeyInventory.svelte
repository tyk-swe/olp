<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import BulkActionBar from '#lib/components/BulkActionBar.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { personOptions } from '#lib/domain/users/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import SelectField from '#lib/components/SelectField.svelte';
  import { validateOverlap } from './keyValidation';
  import QueryView from '#lib/components/QueryView.svelte';
  import ApiKeyTable from './ApiKeyTable.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    apiKeyKeys,
    listApiKeyPage,
    type ApiKey,
    type ApiKeyListFilters,
    type ApiKeyStatusFilter
  } from '#lib/domain/api-keys/api.js';
  import { overviewKeys } from '#lib/features/overview/api.js';

  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { cursorPaginationProps, resetCursor } from '#lib/listing/pagination.js';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';

  import {
    bulkApiKeys,
    claimRotatedApiKeySecret,
    claimRotatedPersonalApiKeySecret,
    getApiKeyPauseRollout,
    pauseApiKey,
    pausePersonalApiKey,
    resumeApiKey,
    resumePersonalApiKey,
    revokeApiKey,
    revokePersonalApiKey,
    rotateApiKey,
    rotatePersonalApiKey,
    type ApiKeySecret,
    type BulkApiKeysAction
  } from '#lib/features/access/api-keys/api.js';
  import type { ConnectionPolicy } from './connectionExample';
  import PersonalApiKeyDialog from './PersonalApiKeyDialog.svelte';
  import SecretDialog from '#lib/components/SecretDialog.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import type { ApiKeyListState } from '#lib/features/access/api-keys/apiKeyListState.js';

  const services = useServiceCapabilities();
  const access = useRole();

  const statusOptions = [
    { value: '', label: 'All statuses' },
    { value: 'active', label: 'Active' },
    { value: 'paused', label: 'Paused' },
    { value: 'expired', label: 'Expired' },
    { value: 'revoked', label: 'Revoked' }
  ] as const;

  const validStatuses = new Set<ApiKeyStatusFilter>(['active', 'paused', 'expired', 'revoked']);

  const rotateMutation = useMutation<'overlap'>();
  const overlapOptions = [
    { value: '0', label: 'No overlap (immediate)' },
    { value: '3600', label: '1 hour' },
    { value: '86400', label: '24 hours' },
    { value: 'custom', label: 'Custom' }
  ] as const;
  const keyMutation = useMutation();
  const bulkMutation = useMutation();
  const busy = $derived(rotateMutation.busy || keyMutation.busy || bulkMutation.busy);
  const busyKey = $derived(rotateMutation.key || keyMutation.key || bulkMutation.key);

  let {
    listState = $bindable(),
    canManage,
    canSelfServe = false,
    currentUserId = '',
    onSecret
  }: {
    listState: ApiKeyListState;
    canManage: boolean;
    canSelfServe?: boolean;
    currentUserId?: string;
    onSecret: (secret: ApiKeySecret, key: ConnectionPolicy, context?: 'created' | 'rotated') => void;
  } = $props();

  const queryClient = useQueryClient();
  let creatingPersonal = $state(false);
  let rotating = $state<ApiKey | null>(null);
  let preset = $state<(typeof overlapOptions)[number]['value']>('0');
  let overlapSeconds = $state('');
  let pauseSavedFor = $state('');
  let selected = $state<string[]>([]);
  let bulkFailureSummary = $state('');
  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  let bulkBarEl = $state<HTMLDivElement>();
  let filtersEl = $state<HTMLElement>();
  let selectAllCheckbox = $state<HTMLInputElement | null>(null);
  let newKeyLinkEl = $state<HTMLAnchorElement>();

  const bulkFocusTargets = [
    () => selectAllCheckbox,
    () => filtersEl?.querySelector<HTMLElement>('input:not(:disabled), select:not(:disabled), button:not(:disabled)'),
    () => newKeyLinkEl
  ] as const;

  function clearSelection() {
    const origin = bulkBarEl;
    selected = [];
    void restoreFocusAfterUnmount(bulkFocusTargets, { origin, preventScroll: true });
  }

  const tableError = $derived(bulkFailureSummary || bulkMutation.error || keyMutation.error);

  const pauseRollout = createQuery(() => ({
    queryKey: apiKeyKeys.pauseRollout(pauseSavedFor),
    queryFn: ({ signal }) => getApiKeyPauseRollout(pauseSavedFor, signal),
    enabled: Boolean(pauseSavedFor),
    refetchInterval: (query) => (query.state.status === 'error' || query.state.data?.enforced ? false : 5000)
  }));

  const memberships = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled: access.allows('GET /api/v1/project-memberships'),
    notifyOnChangeProps: 'all'
  }));

  const searchQuery = $derived(page.url.searchParams.get('q')?.trim() || undefined);
  const statusFilter = $derived.by((): ApiKeyStatusFilter | undefined => {
    const raw = page.url.searchParams.get('status')?.trim().toLowerCase() ?? '';
    return validStatuses.has(raw as ApiKeyStatusFilter) ? (raw as ApiKeyStatusFilter) : undefined;
  });
  const projectFilter = $derived(page.url.searchParams.get('project_id')?.trim().toLowerCase() || undefined);
  const createdBy = $derived(page.url.searchParams.get('created_by')?.trim().toLowerCase() || undefined);

  const activeFilters = $derived<ApiKeyListFilters>({
    q: searchQuery,
    status: statusFilter,
    projectId: projectFilter,
    createdBy
  });
  const hasFilters = $derived(Boolean(searchQuery || statusFilter || projectFilter || createdBy));
  const filterKey = $derived(
    JSON.stringify([searchQuery ?? '', statusFilter ?? '', projectFilter ?? '', createdBy ?? ''])
  );

  let searchInput = $state('');
  let statusInput = $state('');
  let projectInput = $state('');
  let issuer = $state('');

  const cursor = $derived(listState.filterKey === filterKey ? listState.cursor : undefined);

  $effect(() => {
    searchInput = searchQuery ?? '';
    statusInput = statusFilter ?? '';
    projectInput = projectFilter ?? '';
    issuer = createdBy ?? '';
    if (listState.filterKey !== filterKey) {
      resetCursor(listState);
      listState.filterKey = filterKey;
      selected = [];
      bulkFailureSummary = '';
    }
  });

  $effect(() => {
    void listState.cursor;
    selected = [];
  });

  $effect(() => {
    return () => {
      if (searchTimer) clearTimeout(searchTimer);
    };
  });

  const projectChoices = $derived.by(() => {
    const items = memberships.data ?? [];
    const options: { value: string; label: string }[] = [
      { value: '', label: 'All projects' },
      { value: 'installation', label: 'Installation-wide' },
      ...items.map((project) => ({ value: project.id, label: project.name }))
    ];
    if (projectInput && !options.some((option) => option.value === projectInput)) {
      options.push({ value: projectInput, label: projectInput });
    }
    return options;
  });

  const keys = createQuery(() => ({
    queryKey: apiKeyKeys.page(cursor, activeFilters),
    queryFn: ({ signal }) => listApiKeyPage(cursor, signal, activeFilters),
    placeholderData: keepPreviousData
  }));

  let initialFilterKey = '';
  let filterKeyInitialized = false;
  let filterChanged = $state(false);

  $effect(() => {
    const current = filterKey;
    if (!filterKeyInitialized) {
      initialFilterKey = current;
      filterKeyInitialized = true;
      return;
    }
    if (current !== initialFilterKey) {
      filterChanged = true;
    }
  });

  const filterResultStatus = $derived.by(() => {
    if ((!hasFilters && !filterChanged) || keys.isPending || keys.isPlaceholderData || keys.isError || !keys.data) {
      return '';
    }
    const count = keys.data.items.length;
    if (count === 0) return hasFilters ? 'No matching API keys' : 'No API keys';
    if (hasFilters) return count === 1 ? '1 matching API key' : `${count} matching API keys`;
    return count === 1 ? '1 API key' : `${count} API keys`;
  });

  async function updateFilters(patch: Partial<Record<'q' | 'status' | 'project_id' | 'created_by', string>>) {
    const url = new URL(page.url.href);
    for (const [param, raw] of Object.entries(patch)) {
      const value = param === 'q' ? raw.trim() : raw.trim().toLowerCase();
      if (value) url.searchParams.set(param, value);
      else url.searchParams.delete(param);
    }
    const target = url.search
      ? resolve(`keys?${url.searchParams}${url.hash}`)
      : url.hash
        ? resolve(`keys#${url.hash.slice(1)}`)
        : resolve('keys');

    await goto(target, { reset: false });
  }

  function scheduleSearch(value: string) {
    if (searchTimer) clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      void updateFilters({ q: value });
    }, 250);
  }

  function commitSearch(value: string) {
    if (searchTimer) clearTimeout(searchTimer);
    void updateFilters({ q: value });
  }

  async function resetAllFilters() {
    if (searchTimer) clearTimeout(searchTimer);
    searchInput = '';
    statusInput = '';
    projectInput = '';
    issuer = '';
    selected = [];
    bulkFailureSummary = '';
    await updateFilters({ q: '', status: '', project_id: '', created_by: '' });
  }

  function openRotation(key: ApiKey) {
    rotating = key;
    preset = '0';
    overlapSeconds = '';
    rotateMutation.reset();
  }

  function usePersonalEndpoint(key: ApiKey): boolean {
    return (
      !canManage && canSelfServe && key.personal === true && Boolean(currentUserId) && key.created_by === currentUserId
    );
  }

  async function rotate(key: ApiKey) {
    if (busy) return;
    const overlap = validateOverlap(preset === 'custom' ? overlapSeconds : preset);
    if (!rotateMutation.check(overlap)) return;
    const sendRotate = usePersonalEndpoint(key) ? rotatePersonalApiKey : rotateApiKey;
    await rotateMutation.submit(
      { key, seconds: overlap.value },
      (input, requestId) => sendRotate(input.key, input.seconds, requestId),
      async (replacement) => {
        rotating = null;
        onSecret(replacement, key, 'rotated');
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
      },
      { key: `rotate-${key.id}`, serverFields: { overlap_seconds: 'overlap' } }
    );
  }

  async function claimRotatedSecret(key: ApiKey) {
    if (busy) return;
    bulkFailureSummary = '';
    const sendClaim = usePersonalEndpoint(key) ? claimRotatedPersonalApiKeySecret : claimRotatedApiKeySecret;
    await keyMutation.submit(
      { id: key.id },
      (input) => sendClaim(input),
      async (claimed) => {
        onSecret(claimed, key, 'rotated');
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
      },
      { key: `claim-${key.id}` }
    );
  }

  async function runKeyAction(
    key: ApiKey,
    kind: 'pause' | 'resume' | 'revoke',
    send: (input: { id: string; etag: string }, requestId: string) => Promise<unknown>,
    onDone?: () => void
  ) {
    if (busy) return;
    bulkFailureSummary = '';
    await keyMutation.submit(
      { id: key.id, etag: key.etag },
      send,
      async () => {
        onDone?.();
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
        await queryClient.invalidateQueries({ queryKey: overviewKeys.root });
      },
      { key: `${kind}-${key.id}` }
    );
  }

  async function pause(key: ApiKey) {
    const send = usePersonalEndpoint(key) ? pausePersonalApiKey : pauseApiKey;
    await runKeyAction(key, 'pause', send, () => {
      pauseSavedFor = key.id;
    });
  }

  async function resume(key: ApiKey) {
    const send = usePersonalEndpoint(key) ? resumePersonalApiKey : resumeApiKey;
    await runKeyAction(key, 'resume', send, () => {
      if (pauseSavedFor === key.id) pauseSavedFor = '';
    });
  }

  async function revoke(key: ApiKey) {
    if (busy) return;
    if (
      !(await confirmAction({
        title: `Revoke ${key.name}?`,
        body: 'Requests using this key start failing right away. You can’t undo this.',
        confirmLabel: 'Revoke key',
        danger: true
      }))
    )
      return;
    const send = usePersonalEndpoint(key) ? revokePersonalApiKey : revokeApiKey;
    await runKeyAction(key, 'revoke', send);
  }

  async function runBulk(action: BulkApiKeysAction) {
    if (busy || !canManage) return;
    const itemsOnPage = keys.data?.items ?? [];
    const targets = itemsOnPage.filter((item) => selected.includes(item.id));
    if (!targets.length) return;

    const countLabel = `${targets.length} API ${targets.length === 1 ? 'key' : 'keys'}`;
    if (action === 'pause') {
      const confirmed = await confirmAction({
        title: `Pause ${countLabel}?`,
        body: 'Paused keys stop authenticating requests once serving replicas pick up the change. You can resume them later.',
        confirmLabel: `Pause ${targets.length === 1 ? 'key' : 'keys'}`
      });
      if (!confirmed) return;
    } else if (action === 'revoke') {
      const confirmed = await confirmAction({
        title: `Revoke ${countLabel}?`,
        body: 'Requests using these keys will fail immediately. Revocation cannot be undone.',
        confirmLabel: `Revoke ${targets.length === 1 ? 'key' : 'keys'}`,
        danger: true
      });
      if (!confirmed) return;
    }

    bulkFailureSummary = '';
    const nameById = new Map(targets.map((item) => [item.id, item.name]));
    const payload = targets.map((item) => ({ id: item.id, etag: item.etag }));

    const origin = bulkBarEl;
    let clearedSelection = false;

    await bulkMutation.submit(
      { action, items: payload },
      (input, requestId) => bulkApiKeys(input.action, input.items, requestId),
      async (result) => {
        if (action === 'pause' && result.succeeded.length > 0) {
          pauseSavedFor = result.succeeded[0].id;
        } else if (action === 'resume' && result.succeeded.some((item) => item.id === pauseSavedFor)) {
          pauseSavedFor = '';
        }

        selected = result.failed.map((item) => item.id);
        clearedSelection = selected.length === 0;

        if (result.succeeded.length > 0) {
          const verb = action === 'pause' ? 'Paused' : action === 'resume' ? 'Resumed' : 'Revoked';
          notify(`${verb} ${result.succeeded.length} of ${targets.length} API keys.`);
        }
        if (result.failed.length > 0) {
          bulkFailureSummary = result.failed
            .map((failure) => `${nameById.get(failure.id) ?? failure.id}: ${failure.detail}`)
            .join(' ');
        }

        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
        await queryClient.invalidateQueries({ queryKey: overviewKeys.root });
      },
      { key: `bulk-${action}` }
    );
    if (clearedSelection && selected.length === 0) {
      await restoreFocusAfterUnmount(bulkFocusTargets, { origin, preventScroll: true });
    }
  }
</script>

<PageHeader title="API keys">
  {#snippet actions()}
    {#if canSelfServe}
      <Button variant={canManage ? 'secondary' : 'primary'} onclick={() => (creatingPersonal = true)}>
        New personal key
      </Button>
    {/if}
    {#if canManage}<a class="button button-primary" href={resolve('keys/new')} bind:this={newKeyLinkEl}>
        New API key
      </a>
    {/if}
  {/snippet}
</PageHeader>
{#if !services.limitsEnforced}<div class="key-notice">
    <Callout tone="info">Limit and budget policies are saved but not enforced yet.</Callout>
  </div>{/if}
{#if tableError}<div class="key-notice">
    <Callout tone="danger">{tableError}</Callout>
  </div>{/if}
{#if pauseSavedFor}<p class="muted" role="status">
    {pauseRollout.data?.paused && pauseRollout.data.enforced
      ? 'Pause enforced across serving replicas'
      : 'Pause saved. Enforcement across replicas is not yet confirmed.'}
  </p>{/if}

<section class="filter-bar key-filters" aria-label="Filter API keys" bind:this={filtersEl}>
  <div class="filter-search">
    <InputField
      label="Search"
      type="search"
      placeholder="Name or lookup ID"
      bind:value={searchInput}
      oninput={(event) => scheduleSearch(event.currentTarget.value)}
      onkeydown={(event) => {
        if (event.key === 'Enter') {
          event.preventDefault();
          commitSearch(event.currentTarget.value);
        }
      }}
    />
  </div>
  <div class="filter-status">
    <SelectField
      label="Status"
      bind:value={statusInput}
      options={statusOptions}
      onchange={(event) => void updateFilters({ status: event.currentTarget.value })}
    />
  </div>
  <div class="filter-project">
    <SelectField
      label="Project"
      bind:value={projectInput}
      options={projectChoices}
      onchange={(event) => void updateFilters({ project_id: event.currentTarget.value })}
    />
  </div>
  <div class="filter-creator">
    <FormField label="Created by">
      {#snippet control(attributes)}
        <EntityPicker
          {...attributes}
          source={personOptions}
          bind:value={issuer}
          emptyLabel="Anyone"
          onchange={(value) => void updateFilters({ created_by: value })}
        />
      {/snippet}
    </FormField>
  </div>
  <div class="filter-reset">
    <Button variant="quiet" disabled={!hasFilters} onclick={() => void resetAllFilters()}>Reset</Button>
  </div>
</section>

<p class="sr-only" role="status" aria-atomic="true">{filterResultStatus}</p>

{#if canManage && selected.length > 0}
  <BulkActionBar
    label="Selected API keys"
    note="Bulk changes roll out together across serving replicas."
    bind:el={bulkBarEl}
  >
    <div class="bulk-actions-primary">
      <strong>{selected.length} selected</strong>
      <span class="bulk-divider" aria-hidden="true"></span>
      <div class="bulk-buttons">
        <Button
          variant="secondary"
          small
          disabled={busy}
          busy={busyKey === 'bulk-pause'}
          onclick={() => void runBulk('pause')}
        >
          Pause
        </Button>
        <Button
          variant="secondary"
          small
          disabled={busy}
          busy={busyKey === 'bulk-resume'}
          onclick={() => void runBulk('resume')}
        >
          Resume
        </Button>
        <Button
          variant="danger"
          small
          disabled={busy}
          busy={busyKey === 'bulk-revoke'}
          onclick={() => void runBulk('revoke')}
        >
          Revoke
        </Button>
      </div>
    </div>
    <Button variant="quiet" small disabled={busy} onclick={clearSelection}>Clear</Button>
  </BulkActionBar>
{/if}

<QueryView
  query={keys}
  loading="Loading API keys…"
  failure={errorMessage(keys.error)}
  emptyWhen={!keys.isPlaceholderData && !keys.data?.items.length && listState.history.length === 0}
  updating={keys.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState title={hasFilters ? 'No matching API keys' : 'No API keys'}>
      {hasFilters
        ? 'Clear the filters to view all API keys.'
        : 'API keys authenticate inference requests and enforce route and budget limits.'}
      {#snippet action()}
        {#if hasFilters}<Button onclick={() => void resetAllFilters()}>Reset filters</Button>{/if}
        {#if canManage && !hasFilters}<a class="button button-primary" href={resolve('keys/new')}> Create first key </a>
        {:else if canSelfServe && !hasFilters}<Button variant="primary" onclick={() => (creatingPersonal = true)}>
            New personal key
          </Button>
        {/if}
      {/snippet}
    </EmptyState>
  {/snippet}
  <ApiKeyTable
    items={keys.data?.items ?? []}
    {canManage}
    {canSelfServe}
    {currentUserId}
    limitsEnforced={services.limitsEnforced}
    busy={busy || keys.isPlaceholderData}
    refreshing={keys.isPlaceholderData}
    {busyKey}
    bind:selected
    bind:selectAllCheckbox
    onRotate={openRotation}
    onClaimRotatedSecret={claimRotatedSecret}
    onPause={pause}
    onResume={resume}
    onRevoke={revoke}
  />
  <CursorPagination
    {...cursorPaginationProps(listState, keys.isPlaceholderData ? null : keys.data?.nextCursor)}
    label="API key pages"
  />
</QueryView>

{#if creatingPersonal}
  <PersonalApiKeyDialog
    {memberships}
    onClose={() => (creatingPersonal = false)}
    onCreated={(secret, policy) => {
      creatingPersonal = false;
      onSecret(secret, policy, 'created');
    }}
  />
{/if}

{#if rotating}
  <SecretDialog
    title={`Rotate ${rotating.name}`}
    description="Generate a new secret and choose how long the previous secret remains valid. All versions share the key's current permissions, limits and budgets."
    onClose={() => {
      rotating = null;
    }}
  >
    {#snippet children(close)}
      <form
        class="rotation stack"
        onsubmit={(event) => {
          event.preventDefault();
          if (rotating) void rotate(rotating);
        }}
      >
        <fieldset class="stack" disabled={busy || Boolean(rotateMutation.error)}>
          <SelectField
            label="Previous secret overlap"
            data-autofocus
            bind:value={preset}
            options={overlapOptions}
            onchange={rotateMutation.dismiss}
            hint={preset === '0' ? 'All previous secrets stop working on gateway refresh.' : undefined}
            error={preset !== 'custom' ? rotateMutation.fieldErrors.overlap : undefined}
          />
          {#if preset === 'custom'}
            <InputField
              label="Previous-secret overlap (seconds)"
              inputmode="numeric"
              bind:value={overlapSeconds}
              hint="0 to 86400 seconds (24 hours)."
              error={rotateMutation.fieldErrors.overlap}
            />
          {/if}
        </fieldset>
        {#if rotateMutation.error}<Callout tone="danger">
            {rotateMutation.error} Retry uses the same request and overlap to recover its result. Close this dialog to start
            a new rotation.
          </Callout>{/if}
        <div class="form-actions">
          <Button onclick={close} disabled={busy}>Cancel</Button><Button
            variant="primary"
            type="submit"
            disabled={busy}
            aria-busy={rotateMutation.busy}
          >
            Rotate key
          </Button>
        </div>
      </form>
    {/snippet}
  </SecretDialog>
{/if}

<style>
  .key-notice {
    margin-top: 1rem;
  }

  .key-filters {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: 0.75rem;
    margin-top: 1.25rem;
  }

  .filter-search {
    flex: 1 1 14rem;
    min-width: 12rem;
  }

  .filter-status {
    flex: 0 1 10.5rem;
    min-width: 9.5rem;
  }

  .filter-project {
    flex: 0 1 12.5rem;
    min-width: 11rem;
  }

  .filter-creator {
    flex: 0 1 12.5rem;
    min-width: 11rem;
  }

  .filter-reset {
    display: flex;
    align-items: flex-end;
  }

  .key-filters :global(.form-field) {
    width: 100%;
    margin: 0;
  }

  .bulk-actions-primary {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.75rem;
    margin-right: auto;
  }

  .bulk-divider {
    width: 1px;
    height: 1rem;
    background: var(--border);
  }

  .bulk-buttons {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  .rotation .form-actions {
    justify-content: flex-end;
  }
</style>
