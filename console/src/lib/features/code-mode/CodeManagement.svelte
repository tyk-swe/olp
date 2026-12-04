<script lang="ts">
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import { collectCursorPages } from '#lib/management/pagination.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    listCodeAccounts,
    listCodeBudgets,
    listCodePools,
    listCodeRoutes,
    publishCodeRoute,
    type CodeAccount,
    type CodeRoute
  } from '#lib/features/code-mode/api.js';
  import CodeAccountList from './CodeAccountList.svelte';
  import CodeBudgetList from './CodeBudgetList.svelte';
  import { codeKeys } from './codeKeys';
  import CodeManagementDialogs from './CodeManagementDialogs.svelte';
  import CodePoolList from './CodePoolList.svelte';
  import CodeRouteList from './CodeRouteList.svelte';
  import { buildCodeDirectory, fetchPaidRouteProviders } from './inventory';
  import { mutationError, type CodeEditing } from './presentation';
  import { managementSections, type CodeManagementKind } from './sections';

  let {
    projectId,
    kind,
    allowed,
    gatewayURL,
    onGatewayURLChange,
    onDraftChange,
    onQuickSetup
  }: {
    projectId: string;
    kind: CodeManagementKind;
    allowed: boolean;
    gatewayURL: string;
    onGatewayURLChange: (value: string) => void;
    onDraftChange: (dirty: boolean) => void;
    onQuickSetup?: () => void;
  } = $props();

  const access = useRole();
  const section = $derived(managementSections[kind]);
  let editing = $state<CodeEditing | null>(null);
  let editorDirty = $state(false);
  let connectRoute = $state<CodeRoute | null>(null);
  let revisionsRoute = $state<CodeRoute | null>(null);
  let inspectedAccount = $state<CodeAccount | null>(null);
  const paging = $state(emptyCursorHistory());
  const publishMutation = useMutation();
  const refreshAction = useAction();
  const error = $derived(publishMutation.error || refreshAction.error);
  const client = useQueryClient();
  const filters = $derived({ project_id: projectId, cursor: paging.cursor });

  const accounts = createQuery(() => ({
    queryKey: codeKeys.collection('accounts', filters),
    queryFn: ({ signal }) => listCodeAccounts(filters, signal),
    enabled: kind === 'accounts',
    placeholderData: keepPreviousData
  }));
  const pools = createQuery(() => ({
    queryKey: codeKeys.collection('pools', filters),
    queryFn: ({ signal }) => listCodePools(filters, signal),
    enabled: kind === 'pools',
    placeholderData: keepPreviousData
  }));
  const routes = createQuery(() => ({
    queryKey: codeKeys.collection('routes', filters),
    queryFn: ({ signal }) => listCodeRoutes(filters, signal),
    enabled: kind === 'routes',
    placeholderData: keepPreviousData
  }));
  const budgets = createQuery(() => ({
    queryKey: codeKeys.collection('budgets', filters),
    queryFn: ({ signal }) => listCodeBudgets(filters, signal),
    enabled: kind === 'budgets',
    placeholderData: keepPreviousData
  }));
  const selected = $derived({ accounts, pools, routes, budgets }[kind]);

  const allProviders = createQuery(() => ({
    ...providerQueries.all(),
    enabled: kind === 'accounts'
  }));
  const allKeys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled:
      (kind === 'pools' || kind === 'budgets') &&
      access.allows('GET /api/v1/api-keys')
  }));
  const allMembers = createQuery(() => ({
    ...projectQueries.allMembers(projectId),
    enabled:
      kind === 'pools' &&
      access.allows('GET /api/v1/projects/{project_id}/members')
  }));

  const pageParams = (cursor?: string) => ({
    project_id: projectId,
    cursor,
    limit: COLLECTION_PAGE_SIZE
  });

  const directoryRefs = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, `refs-${kind}`),
    queryFn: async ({ signal }) => {
      const [refAccounts, refPools, refRoutes] = await Promise.all([
        kind === 'pools' || kind === 'routes' || kind === 'accounts'
          ? collectCursorPages((cursor) =>
              listCodeAccounts(pageParams(cursor), signal)
            )
          : [],
        kind === 'routes'
          ? collectCursorPages((cursor) =>
              listCodePools(pageParams(cursor), signal)
            )
          : [],
        kind === 'budgets'
          ? collectCursorPages((cursor) =>
              listCodeRoutes(pageParams(cursor), signal)
            )
          : []
      ]);
      return { accounts: refAccounts, pools: refPools, routes: refRoutes };
    }
  }));

  const editorProviders = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'paid-providers'),
    queryFn: ({ signal }) => fetchPaidRouteProviders(projectId, signal),
    enabled: !!editing && kind === 'routes'
  }));

  const directory = $derived(
    buildCodeDirectory({
      accounts: directoryRefs.data?.accounts ?? accounts.data?.items,
      pools: directoryRefs.data?.pools ?? pools.data?.items,
      routes: directoryRefs.data?.routes ?? routes.data?.items,
      providers: allProviders.data,
      keys: allKeys.data,
      members: allMembers.data,
      currentUser: access.user
    })
  );

  function setDirty(dirty: boolean) {
    editorDirty = dirty;
    onDraftChange(dirty);
  }

  async function saved() {
    editing = null;
    setDirty(false);
    notify('Changes saved.');
    publishMutation.dismiss();
    await refreshAction.run(
      () =>
        client.invalidateQueries(
          { queryKey: codeKeys.root },
          { throwOnError: true }
        ),
      undefined,
      {
        key: 'refresh',
        failure: (cause) =>
          `Changes saved, but refreshing failed. ${errorMessage(cause)}`
      }
    );
  }

  async function publish(route: CodeRoute) {
    if (
      publishMutation.busy ||
      !allowed ||
      !(await confirmAction({
        title: `Publish /code/${route.slug}?`,
        body: route.codex_cli_identity
          ? 'Codex CLI identity compatibility is enabled and normalizes client identity headers and request structure on native Codex traffic. This may violate provider terms and risk account suspension.'
          : 'This makes the current route draft live and freezes its provider connections.',
        confirmLabel: 'Publish'
      }))
    )
      return;
    refreshAction.dismiss();
    await publishMutation.submit(
      { id: route.id, etag: route.etag },
      (submission, requestId) => publishCodeRoute(submission, requestId),
      async (published) => {
        notify(
          `Published /code/${published.slug} (Revision ${published.revision}).`
        );
        await client.invalidateQueries(
          { queryKey: codeKeys.root },
          { throwOnError: true }
        );
      },
      {
        key: route.id,
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Route published, but refreshing failed. ${errorMessage(cause)}`
            : mutationError(cause)
      }
    );
  }

  const editorTitle = $derived(
    editing ? `${editing.current ? 'Edit' : 'Create'} ${section.noun}` : ''
  );
</script>

<div class="section management">
  <div class="toolbar">
    <div class="page-actions">
      {#if allowed}
        <button
          type="button"
          class="button button-primary button-sm"
          disabled={!!editing || publishMutation.busy}
          onclick={() => (editing = { kind })}
        >
          Create {section.noun}
        </button>
      {/if}
      <button
        type="button"
        class="button button-secondary button-sm"
        disabled={publishMutation.busy || selected.isFetching}
        aria-busy={selected.isFetching}
        onclick={() => selected.refetch()}
      >
        Refresh
      </button>
    </div>
  </div>

  {#if !allowed}
    <ReadOnlyNote>
      Read only. Changes require configure permission and project manager or
      global authority.
    </ReadOnlyNote>
  {/if}
  {#if error}<Callout tone="danger">{error}</Callout>{/if}

  <QueryView
    query={selected}
    loading={`Loading ${kind}…`}
    updating={selected.isPlaceholderData}
    emptyWhen={!selected.isPlaceholderData && !selected.data?.items.length}
  >
    {#snippet empty()}
      {#if kind === 'routes'}
        <EmptyState title="No code routes yet">
          Connect a subscription account, assign an API key, and generate setup
          for Codex CLI, Claude Code, or OpenCode in one guided flow.
          {#snippet action()}
            {#if allowed}
              <div class="empty-actions">
                {#if onQuickSetup}
                  <button
                    type="button"
                    class="button button-primary"
                    onclick={onQuickSetup}
                  >
                    Quick setup
                  </button>
                {/if}
                <button
                  type="button"
                  class="button button-secondary"
                  onclick={() => (editing = { kind: 'routes' })}
                >
                  Create route manually
                </button>
              </div>
            {/if}
          {/snippet}
        </EmptyState>
      {:else}
        <EmptyState title={`No ${section.empty} in this project`}>
          {#snippet action()}
            {#if allowed}
              <button
                type="button"
                class="button button-primary"
                onclick={() => (editing = { kind })}
              >
                Create {section.noun}
              </button>
            {/if}
          {/snippet}
        </EmptyState>
      {/if}
    {/snippet}

    {#if kind === 'accounts'}
      <CodeAccountList
        items={accounts.data?.items ?? []}
        {directory}
        {allowed}
        busy={!!editing || publishMutation.busy || accounts.isPlaceholderData}
        onEdit={(account) => (editing = { kind: 'accounts', current: account })}
        onInspect={(account) => (inspectedAccount = account)}
      />
    {:else if kind === 'pools'}
      <CodePoolList
        items={pools.data?.items ?? []}
        {directory}
        {allowed}
        busy={!!editing || pools.isPlaceholderData}
        onEdit={(pool) => (editing = { kind: 'pools', current: pool })}
      />
    {:else if kind === 'routes'}
      <CodeRouteList
        items={routes.data?.items ?? []}
        {directory}
        {allowed}
        busy={!!editing || publishMutation.busy || routes.isPlaceholderData}
        onEdit={(route) => (editing = { kind: 'routes', current: route })}
        onPublish={publish}
        onConnect={(route) => (connectRoute = route)}
        onRevisions={(route) => (revisionsRoute = route)}
      />
    {:else}
      <CodeBudgetList
        items={budgets.data?.items ?? []}
        {directory}
        {allowed}
        busy={!!editing || budgets.isPlaceholderData}
        onEdit={(budget) => (editing = { kind: 'budgets', current: budget })}
      />
    {/if}
  </QueryView>

  <CursorPagination
    {...cursorPaginationProps(
      paging,
      selected.isPlaceholderData ? undefined : selected.data?.nextCursor
    )}
    label={`${kind} pages`}
  />
</div>

<CodeManagementDialogs
  {editing}
  {editorTitle}
  {editorDirty}
  {projectId}
  {allowed}
  refsData={directoryRefs.data}
  refsError={directoryRefs.isError ? directoryRefs.error : null}
  providers={editorProviders.data ?? []}
  {directory}
  {connectRoute}
  {revisionsRoute}
  {inspectedAccount}
  {gatewayURL}
  {onGatewayURLChange}
  onDraftChange={setDirty}
  onRetryRefs={() => directoryRefs.refetch()}
  onSaved={saved}
  onCloseEditor={() => {
    editing = null;
    setDirty(false);
  }}
  onCloseConnect={() => (connectRoute = null)}
  onCloseRevisions={() => (revisionsRoute = null)}
  onCloseInspect={() => (inspectedAccount = null)}
/>

<style>
  .management {
    display: grid;
    gap: 1rem;
    margin-top: 0;
  }

  .empty-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.5rem;
  }
</style>
