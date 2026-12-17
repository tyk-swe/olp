<script lang="ts">
  import type { RunnerSelection } from './runners/drafts.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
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
  import CodeSetupWizard from './setup/CodeSetupWizard.svelte';
  import CodeAccountList from '#lib/features/code-mode/accounts/CodeAccountList.svelte';
  import RunnerPanel from './runners/RunnerPanel.svelte';
  import SharePanel from './sharing/SharePanel.svelte';
  import CodeBudgetList from './CodeBudgetList.svelte';
  import { codeKeys } from './api';
  import { useCodeManagementInventory } from './queries.svelte';
  import CodeManagementDialogs from './CodeManagementDialogs.svelte';
  import CodePoolList from './CodePoolList.svelte';
  import CodeRouteList from '#lib/features/code-mode/routes/CodeRouteList.svelte';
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
    initialRunner
  }: {
    projectId: string;
    kind: CodeManagementKind;
    allowed: boolean;
    gatewayURL: string;
    onGatewayURLChange: (value: string) => void;
    onDraftChange: (dirty: boolean) => void;
    initialRunner?: RunnerSelection;
  } = $props();

  const access = useRole();
  let setupOpen = $state(false);
  function openSetup() {
    setupOpen = true;
  }

  function closeSetup() {
    setupOpen = false;
  }

  let sharingOpen = $state(false);
  const canViewActivity = $derived(access.allows('GET /api/v1/code/attempts'));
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

  const allProviders = createQuery(() => ({ ...providerQueries.all(), enabled: kind === 'accounts' }));
  const allKeys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: (kind === 'pools' || kind === 'budgets') && access.allows('GET /api/v1/api-keys')
  }));
  const allMembers = createQuery(() => ({
    ...projectQueries.allMembers(projectId),
    enabled: kind === 'pools' && access.allows('GET /api/v1/projects/{project_id}/members')
  }));

  const refs = useCodeManagementInventory(
    () => projectId,
    () => kind
  );

  const editorProviders = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'paid-providers'),
    queryFn: ({ signal }) => fetchPaidRouteProviders(projectId, signal),
    enabled: editing?.kind === 'routes'
  }));

  const directory = $derived(
    buildCodeDirectory({
      accounts: refs.data?.accounts ?? accounts.data?.items,
      pools: refs.data?.pools ?? pools.data?.items,
      routes: refs.data?.routes ?? routes.data?.items,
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
      () => client.invalidateQueries({ queryKey: codeKeys.root }, { throwOnError: true }),
      undefined,
      { key: 'refresh', failure: (cause) => `Changes saved, but refreshing failed. ${errorMessage(cause)}` }
    );
  }

  async function publish(route: CodeRoute) {
    if (
      publishMutation.busy ||
      !allowed ||
      (route.codex_cli_identity &&
        !(await confirmAction({
          title: `Publish /code/${route.slug}?`,
          body: 'Codex CLI identity compatibility is enabled and normalizes client identity headers and request structure on native Codex traffic. This may violate provider terms and risk account suspension.',
          confirmLabel: 'Publish'
        })))
    )
      return;
    refreshAction.dismiss();
    await publishMutation.submit(
      { id: route.id, etag: route.etag },
      (submission, requestId) => publishCodeRoute(submission, requestId),
      async (published) => {
        notify(`Published /code/${published.slug} (Revision ${published.revision}).`);
        await client.invalidateQueries({ queryKey: codeKeys.root }, { throwOnError: true });
      },
      {
        key: route.id,
        failure: (cause, stage) =>
          stage === 'accept' ? `Route published, but refreshing failed. ${errorMessage(cause)}` : mutationError(cause)
      }
    );
  }

  const editorTitle = $derived(
    editing ? `${editing.current ? 'Edit' : 'Create'} ${managementSections[editing.kind].noun}` : ''
  );
</script>

{#snippet actions()}
  {#if allowed}
    {#if kind === 'routes'}
      <Button small variant="primary" onclick={openSetup}>Set up a client</Button>
    {/if}
    <Button
      variant={kind === 'routes' ? 'secondary' : 'primary'}
      small
      disabled={!!editing || publishMutation.busy}
      onclick={() => (editing = { kind })}
    >
      {kind === 'routes' ? 'Create route manually' : `Create ${section.noun}`}
    </Button>
  {/if}
  {#if kind === 'accounts' && access.allows('GET /api/v1/code/plugin-shares')}
    <Button small aria-expanded={sharingOpen} onclick={() => (sharingOpen = !sharingOpen)}>
      Paired account sharing
    </Button>
  {/if}
  <Button small busy={selected.isFetching} disabled={publishMutation.busy} onclick={() => selected.refetch()}>
    Refresh
  </Button>
{/snippet}

<div class="section management stack stacked-table">
  {#if kind === 'accounts'}
    <RunnerPanel {projectId} canConfigure={allowed} {actions} {initialRunner} />
    {#if sharingOpen && access.allows('GET /api/v1/code/plugin-shares')}
      <SharePanel />
    {/if}
  {:else if kind !== 'routes' || routes.data?.items.length || paging.cursor}
    <div class="page-actions">{@render actions()}</div>
  {/if}

  <FormErrorSummary message={error} />

  {#if kind === 'accounts'}
    <CodeAccountList
      query={accounts}
      {paging}
      {directory}
      {allowed}
      busy={!!editing || publishMutation.busy || accounts.isPlaceholderData}
      onEdit={(account) => (editing = { kind: 'accounts', current: account })}
      {canViewActivity}
      onInspect={(account) => (inspectedAccount = account)}
    />
  {:else if kind === 'pools'}
    <CodePoolList
      query={pools}
      {paging}
      {directory}
      {allowed}
      busy={!!editing || pools.isPlaceholderData}
      onEdit={(pool) => (editing = { kind: 'pools', current: pool })}
    />
  {:else if kind === 'routes'}
    <CodeRouteList
      query={routes}
      {paging}
      {directory}
      {allowed}
      busy={!!editing || publishMutation.busy || routes.isPlaceholderData}
      onCreate={() => (editing = { kind: 'routes' })}
      onQuickSetup={openSetup}
      {canViewActivity}
      onEditPool={(pool) => (editing = { kind: 'pools', current: pool })}
      onEdit={(route) => (editing = { kind: 'routes', current: route })}
      onPublish={publish}
      onConnect={(route) => (connectRoute = route)}
      onRevisions={(route) => (revisionsRoute = route)}
    />
  {:else}
    <CodeBudgetList
      query={budgets}
      {paging}
      {directory}
      {allowed}
      busy={!!editing || budgets.isPlaceholderData}
      onEdit={(budget) => (editing = { kind: 'budgets', current: budget })}
    />
  {/if}
</div>

{#if setupOpen && allowed}
  <CodeSetupWizard
    {projectId}
    {gatewayURL}
    {onGatewayURLChange}
    {onDraftChange}
    onClose={closeSetup}
    onManual={() => {
      closeSetup();
      editing = { kind: 'routes', paid: true };
    }}
  />
{/if}

<CodeManagementDialogs
  {editing}
  {editorTitle}
  {editorDirty}
  {projectId}
  {allowed}
  refsData={refs.data}
  refsError={refs.error}
  providers={editorProviders.data ?? []}
  {directory}
  {connectRoute}
  {revisionsRoute}
  {inspectedAccount}
  {gatewayURL}
  {onGatewayURLChange}
  onDraftChange={setDirty}
  onRetryRefs={refs.retry}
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
    min-width: 0;
    gap: var(--space-tight);
    margin-top: 0;
  }

  .management > :global(.scroll-table) {
    margin-top: 0;
  }

  .management :global(td summary) {
    cursor: pointer;
  }

  @media (max-width: 48rem) {
    .management > :global(.scroll-table .data-table tbody tr) {
      row-gap: 0.5rem;
      padding-block: 1rem;
    }
    .management > :global(.scroll-table .row-actions) {
      justify-content: flex-start;
    }
  }
</style>
