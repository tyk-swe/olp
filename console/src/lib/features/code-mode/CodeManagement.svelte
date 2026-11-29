<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { readResult } from '#lib/editing/result.js';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import {
    listCodeAccounts,
    listCodePools,
    listCodeRoutes,
    listCodeBudgets,
    publishCodeRoute,
    type CodeRoute
  } from '#lib/features/code-mode/api.js';
  import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import { collectCursorPages } from '#lib/management/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    emptyCursorHistory,
    cursorPaginationProps
  } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { codeKeys } from './codeKeys';
  import { mutationError, type CodeEditing } from './presentation';
  import {
    listProviders,
    listCredentialSlots
  } from '#lib/domain/providers/api.js';
  import ResourceEditor from './ResourceEditor.svelte';
  import CodeAccountList from './CodeAccountList.svelte';
  import CodeBudgetList from './CodeBudgetList.svelte';
  import CodePoolList from './CodePoolList.svelte';
  import CodeRouteList from './CodeRouteList.svelte';
  import { managementSections, type CodeManagementKind } from './sections';

  let {
    projectId,
    kind,
    allowed,
    gatewayURL,
    onDraftChange
  }: {
    projectId: string;
    kind: CodeManagementKind;
    allowed: boolean;
    gatewayURL: string;
    onDraftChange: (dirty: boolean) => void;
  } = $props();
  const section = $derived(managementSections[kind]);
  let editing = $state<CodeEditing | null>(null);
  const paging = $state(emptyCursorHistory());
  const publishMutation = useMutation();
  let error = $state('');
  let draftSaved = $state(false);
  let detail = $state('');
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

  async function routeProviders(project: string, signal: AbortSignal) {
    const eligible = (await listProviders(signal)).filter(
      (provider) =>
        provider.project_id === project &&
        provider.state === 'active' &&
        provider.kind !== 'plugin'
    );
    return Promise.all(
      eligible.map(async (provider) => ({
        id: provider.id,
        name: provider.name,
        slots: (await listCredentialSlots(provider.id, signal)).items.filter(
          (slot) => slot.enabled && slot.credential_version_id
        )
      }))
    );
  }

  const inventory = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, kind),
    queryFn: async ({ signal }) => {
      const page = (cursor?: string) => ({
        project_id: projectId,
        cursor,
        limit: COLLECTION_PAGE_SIZE
      });
      const [providers, accounts, pools, routes] = await Promise.all([
        kind === 'routes' ? routeProviders(projectId, signal) : [],
        kind === 'pools' || kind === 'routes'
          ? collectCursorPages((cursor) =>
              listCodeAccounts(page(cursor), signal)
            )
          : [],
        kind === 'routes'
          ? collectCursorPages((cursor) => listCodePools(page(cursor), signal))
          : [],
        kind === 'budgets'
          ? collectCursorPages((cursor) => listCodeRoutes(page(cursor), signal))
          : []
      ]);
      return { providers, accounts, pools, routes };
    },
    enabled: !!editing
  }));
  async function saved() {
    editing = null;
    onDraftChange(false);
    draftSaved = kind === 'routes';
    if (kind !== 'routes') notify('Changes saved.');
    const refreshed = await readResult(() =>
      client.invalidateQueries(
        { queryKey: codeKeys.root },
        { throwOnError: true }
      )
    );
    if (!refreshed.ok)
      error = `Changes saved, but refreshing failed. Use Refresh to reload. ${errorMessage(refreshed.error)}`;
  }
  async function publish(route: CodeRoute) {
    if (
      publishMutation.busy ||
      !allowed ||
      !(await confirmAction({
        title: `Publish ${route.slug}?`,
        body: `Provider connections are captured without a test request.${route.codex_cli_identity ? ' Codex CLI identity compatibility fills Originator=codex_cli_rs only when every supplied Originator value is absent or blank on Codex subscription HTTP and WebSocket requests. Explicit identity headers, User-Agent, prompts, tools, reasoning and state are kept. This may break the provider’s terms and risk account suspension.' : ' Codex CLI identity compatibility is off. Identity headers and prompts are kept.'}`,
        confirmLabel: 'Publish'
      }))
    )
      return;
    error = '';
    draftSaved = false;
    await publishMutation.submit(
      { id: route.id, etag: route.etag },
      (submission, requestId) => publishCodeRoute(submission, requestId),
      async (_, current) => {
        notify(
          'Route published without synthetic inference. Serving health and qualification remain separate.'
        );
        await client.invalidateQueries(
          { queryKey: codeKeys.root },
          { throwOnError: true }
        );
        if (!current()) return;
      },
      {
        key: route.id,
        failure: (e, stage) =>
          stage === 'accept'
            ? `Route published, but refreshing failed. ${errorMessage(e)}`
            : mutationError(e)
      }
    );
    error = publishMutation.error;
  }
</script>

<div class="section management">
  <div class="section-heading">
    <h2>{section.title}</h2>
    <div class="page-actions">
      {#if allowed}<button
          type="button"
          class="button button-primary button-sm"
          disabled={!!editing || publishMutation.busy}
          onclick={() => (editing = { kind })}
        >
          Create {section.noun}
        </button>{/if}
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
  {#if !allowed}<ReadOnlyNote>
      Read only. Changes require configure permission and project manager or
      global authority.
    </ReadOnlyNote>{/if}
  {#if error}<p role="alert" class="inline-problem">{error}</p>{/if}
  {#if draftSaved}<Callout tone="success">
      Draft saved. Publish to change serving configuration.
    </Callout>{/if}
  {#if editing}
    {#if inventory.isError}<Callout tone="danger">
        {errorMessage(inventory.error)}
        {#snippet actions()}
          <button
            class="button button-secondary"
            type="button"
            onclick={() => inventory.refetch()}
          >
            Retry choices
          </button>
          {#if !inventory.data}
            <button
              class="button button-secondary"
              type="button"
              onclick={() => (editing = null)}
            >
              Cancel
            </button>
          {/if}
        {/snippet}
      </Callout>
    {/if}
    {#if inventory.data}
      {#key editing}<ResourceEditor
          {editing}
          {projectId}
          {allowed}
          {onDraftChange}
          {...inventory.data}
          onSaved={saved}
          onCancel={() => (editing = null)}
        />{/key}
    {:else if !inventory.isError}<Skeleton
        label="Loading editor choices…"
        rows={3}
      />{/if}
  {/if}
  <QueryView
    query={selected}
    loading={`Loading ${kind}…`}
    updating={selected.isPlaceholderData}
    emptyWhen={!selected.isPlaceholderData && !selected.data?.items.length}
  >
    {#snippet empty()}
      <EmptyState title={`No ${section.empty} in this project`} />
    {/snippet}
    {#if kind === 'accounts'}
      <CodeAccountList
        items={accounts.data?.items ?? []}
        {allowed}
        busy={!!editing || publishMutation.busy || accounts.isPlaceholderData}
        onEdit={(account) => (editing = { kind: 'accounts', current: account })}
      />
    {:else if kind === 'pools'}
      <CodePoolList
        items={pools.data?.items ?? []}
        {allowed}
        busy={!!editing || pools.isPlaceholderData}
        onEdit={(pool) => (editing = { kind: 'pools', current: pool })}
      />
    {:else if kind === 'routes'}
      <CodeRouteList
        items={routes.data?.items ?? []}
        {allowed}
        busy={!!editing || publishMutation.busy || routes.isPlaceholderData}
        bind:detail
        {gatewayURL}
        onEdit={(route) => (editing = { kind: 'routes', current: route })}
        onPublish={publish}
      />
    {:else}
      <CodeBudgetList
        items={budgets.data?.items ?? []}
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

<style>
  .management {
    display: grid;
    gap: 1rem;
    margin-top: 0;
  }
</style>
