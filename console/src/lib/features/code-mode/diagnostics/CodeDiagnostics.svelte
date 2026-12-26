<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { cursorPaginationProps, emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    listCodeAttempts,
    listCodeBindings,
    listCodeDecisions,
    listCodeRefusals,
    listCodeTokenWindows,
    retireCodeBinding,
    type CodeBinding
  } from '#lib/features/code-mode/api.js';
  import CodeActivityPanels from './CodeActivityPanels.svelte';
  import CodeAttemptList from './CodeAttemptList.svelte';
  import CodeBindingList from './CodeBindingList.svelte';
  import CodeDiagnosticFilters from './CodeDiagnosticFilters.svelte';
  import { codeKeys } from '#lib/features/code-mode/api.js';
  import { codeQueries } from '#lib/features/code-mode/queries.svelte.js';
  import { buildCodeDirectory, shortId } from '#lib/features/code-mode/inventory.js';
  import { mutationError } from '#lib/features/code-mode/presentation.js';
  import { diagnosticSections, emptyFilterForm, type CodeDiagnosticsKind } from '#lib/features/code-mode/sections.js';

  const retireMutation = useMutation();
  const access = useRole();

  let {
    projectId,
    initialRoute = '',
    initialAccount = '',
    kind: initialKind = 'attempts',
    allowed
  }: {
    projectId: string;
    initialRoute?: string;
    initialAccount?: string;
    kind?: CodeDiagnosticsKind;
    allowed: boolean;
  } = $props();

  let kind = $derived<CodeDiagnosticsKind>(initialKind);

  const viewItems: { value: CodeDiagnosticsKind; label: string }[] = [
    { value: 'attempts', label: diagnosticSections.attempts.label },
    { value: 'bindings', label: diagnosticSections.bindings.label },
    { value: 'refusals', label: diagnosticSections.refusals.label },
    { value: 'token-windows', label: diagnosticSections['token-windows'].label }
  ];

  const section = $derived(diagnosticSections[kind]);
  let applied = $state(untrack(() => ({ ...emptyFilterForm, route: initialRoute, account: initialAccount })));
  let filterForm = $state(untrack(() => ({ ...applied })));
  const paging = $state(emptyCursorHistory());
  const client = useQueryClient();

  const filters = $derived({
    project_id: projectId,
    cursor: paging.cursor,
    attempt_id: (kind === 'attempts' && applied.attempt) || undefined,
    end_user_digest: (section.filters.endUser && applied.endUser) || undefined,
    route_id: (section.filters.route && applied.route) || undefined,
    api_key_id: (section.filters.key && applied.key) || undefined,
    account_id: (section.filters.account && applied.account) || undefined,
    binding_id: (section.filters.binding && applied.binding) || undefined
  });

  const bindings = createQuery(() => ({
    queryKey: codeKeys.collection('bindings', filters),
    queryFn: ({ signal }) => listCodeBindings(filters, signal),
    enabled: kind === 'bindings',
    placeholderData: keepPreviousData
  }));
  const attempts = createQuery(() => ({
    queryKey: codeKeys.collection('attempts', filters),
    queryFn: ({ signal }) => listCodeAttempts(filters, signal),
    enabled: kind === 'attempts',
    placeholderData: keepPreviousData
  }));
  const accounts = createQuery(() => ({ ...codeQueries.allAccounts(projectId), enabled: section.filters.account }));
  const refRoutes = createQuery(() => ({ ...codeQueries.allRoutes(projectId), enabled: section.filters.route }));
  const refKeys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: section.filters.key && access.allows('GET /api/v1/api-keys')
  }));

  const decisionAttemptIds = $derived(
    (attempts.data?.items ?? []).filter((attempt) => !attempt.paid_provider_id).map((attempt) => attempt.id)
  );
  const decisions = createQuery(() => {
    const ids = decisionAttemptIds;
    return {
      queryKey: codeKeys.attemptDecisions(projectId, ids),
      queryFn: ({ signal }) =>
        listCodeDecisions({ project_id: projectId, attempt_ids: ids.join(','), limit: ids.length }, signal),
      enabled: kind === 'attempts' && ids.length > 0
    };
  });
  const decisionByAttempt = $derived(
    new Map((decisions.data?.items ?? []).map((decision) => [decision.attempt_id, decision] as const))
  );
  const refusals = createQuery(() => ({
    queryKey: codeKeys.collection('refusals', filters),
    queryFn: ({ signal }) => listCodeRefusals(filters, signal),
    enabled: kind === 'refusals',
    placeholderData: keepPreviousData
  }));
  const windows = createQuery(() => ({
    queryKey: codeKeys.collection('token-windows', filters),
    queryFn: ({ signal }) => listCodeTokenWindows(filters, signal),
    enabled: kind === 'token-windows',
    placeholderData: keepPreviousData
  }));

  const selected = $derived({ bindings, attempts, refusals, 'token-windows': windows }[kind]);
  const diagnosticItemLabels: Record<CodeDiagnosticsKind, readonly [string, string]> = {
    attempts: ['attempt', 'attempts'],
    bindings: ['binding', 'bindings'],
    refusals: ['refusal', 'refusals'],
    'token-windows': ['token window', 'token windows']
  };
  const filtering = $derived(
    Boolean(
      filters.attempt_id ||
      filters.end_user_digest ||
      filters.route_id ||
      filters.api_key_id ||
      filters.account_id ||
      filters.binding_id
    )
  );

  const directory = $derived(
    buildCodeDirectory({
      accounts: accounts.data,
      routes: refRoutes.data,
      keys: (refKeys.data ?? []).filter((key) => key.project_id === projectId)
    })
  );

  function switchKind(value: string) {
    const next = viewItems.find((item) => item.value === value);
    if (!next || next.value === kind) return;
    kind = next.value;
    filterForm = { ...applied };
    resetCursor(paging);
  }

  function updateFilters(next: typeof emptyFilterForm) {
    applied = next;
    filterForm = { ...next };
    resetCursor(paging);
  }

  function apply(event: SubmitEvent) {
    event.preventDefault();
    updateFilters({ ...filterForm });
  }

  function clearFilters() {
    updateFilters({ ...emptyFilterForm });
  }

  function showConversation(bindingId: string) {
    kind = 'attempts';
    updateFilters({ ...applied, attempt: '', binding: bindingId });
  }

  function showSource(attemptId: string) {
    updateFilters({ ...applied, attempt: attemptId, account: '', binding: '' });
  }

  function filterEndUser(digest: string) {
    updateFilters({ ...applied, endUser: digest });
  }

  async function refresh() {
    await Promise.all([
      selected.refetch(),
      ...(kind === 'attempts' && decisionAttemptIds.length ? [decisions.refetch()] : []),
      ...(section.filters.account ? [accounts.refetch()] : [])
    ]);
  }

  async function retire(item: CodeBinding) {
    if (
      !allowed ||
      retireMutation.key ||
      !(await confirmAction({
        title: `Retire conversation tree ${shortId(item.root_id)}?`,
        body: 'Every child and resume will be refused from now on, and the tree cannot be moved to another account. You cannot undo this.',
        confirmLabel: 'Retire tree',
        danger: true
      }))
    )
      return;
    await retireMutation.submit(
      item.id,
      (input, requestId) => retireCodeBinding(input, requestId),
      async () => {
        notify('Tree permanently retired. Start a fresh conversation to use another eligible account.');
        await client.invalidateQueries({ queryKey: codeKeys.root }, { throwOnError: true });
      },
      {
        key: item.id,
        failure: (cause, stage) =>
          stage === 'accept' ? `Binding retired, but refreshing failed. ${errorMessage(cause)}` : mutationError(cause)
      }
    );
  }
</script>

<section class="section diagnostics stack" aria-label="Code-mode activity">
  <div class="activity-bar">
    <SegmentedRadioGroup
      label="Activity view"
      name="code-activity-view"
      value={kind}
      items={viewItems}
      onChange={switchKind}
    />
    <Button small busy={selected.isFetching} disabled={accounts.isFetching || !!retireMutation.key} onclick={refresh}>
      Refresh
    </Button>
  </div>

  <CodeDiagnosticFilters
    bind:filterForm
    {section}
    {kind}
    routes={refRoutes.data ?? []}
    accounts={accounts.data ?? []}
    keys={(refKeys.data ?? []).filter((key) => key.project_id === projectId)}
    onApply={apply}
    onClear={clearFilters}
  />

  <FormErrorSummary message={retireMutation.error} />

  <FilterStatus
    count={selected.data?.items.length ?? 0}
    {filtering}
    filterKey={`${kind}:${JSON.stringify(filters)}`}
    itemLabel={diagnosticItemLabels[kind]}
    paginated={Boolean(selected.data?.nextCursor || paging.cursor || paging.history.length)}
    emptyMessage={`No matching ${section.empty}`}
    pending={selected.isPending || selected.isError || selected.isFetching || selected.isPlaceholderData}
    debounceMs={0}
  />

  <QueryView
    query={selected}
    loading="Loading activity…"
    updating={selected.isPlaceholderData}
    emptyWhen={!selected.isPlaceholderData && !selected.data?.items.length}
  >
    {#snippet empty()}
      <EmptyState title={`No matching ${section.empty}`}>
        {#if kind === 'attempts' && applied.attempt}
          The source attempt may be unavailable under your current project access.
        {/if}
      </EmptyState>
    {/snippet}

    {#if kind === 'bindings'}
      <CodeBindingList
        items={bindings.data?.items ?? []}
        {directory}
        {allowed}
        retiringKey={retireMutation.key}
        stale={bindings.isPlaceholderData}
        onShowAttempts={showConversation}
        onRetire={retire}
      />
    {:else if kind === 'attempts'}
      <CodeAttemptList
        items={attempts.data?.items ?? []}
        accounts={accounts.data ?? []}
        {directory}
        accountsPending={accounts.isPending}
        {decisionByAttempt}
        decisionsPending={decisions.isPending}
        decisionsError={decisions.error}
        stale={attempts.isPlaceholderData}
        onShowSource={showSource}
        onShowConversation={showConversation}
      />
    {:else}
      <CodeActivityPanels
        {kind}
        refusals={refusals.data?.items ?? []}
        windows={windows.data?.items ?? []}
        {directory}
        onFilterEndUser={filterEndUser}
      />
    {/if}
  </QueryView>

  {#if paging.cursor || selected.data?.nextCursor}
    <CursorPagination
      {...cursorPaginationProps(paging, selected.isPlaceholderData ? undefined : selected.data?.nextCursor)}
      label="Activity pages"
    />
  {/if}
</section>

<style>
  .diagnostics {
    margin-top: 0;
  }

  .activity-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }
</style>
