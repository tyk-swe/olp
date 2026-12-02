<script lang="ts">
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import { confirmAction } from '#lib/components/confirm.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory,
    resetCursor
  } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import { collectCursorPages } from '#lib/management/pagination.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    listCodeAccounts,
    listCodeAttempts,
    listCodeBindings,
    listCodeDecisions,
    listCodeRefusals,
    listCodeRoutes,
    listCodeTokenWindows,
    retireCodeBinding,
    type CodeAttemptsQuery,
    type CodeBinding,
    type CodeBindingsQuery,
    type CodeDecisionsQuery,
    type CodeRefusalsQuery,
    type CodeTokenWindowsQuery
  } from '#lib/features/code-mode/api.js';
  import CodeActivityPanels from './CodeActivityPanels.svelte';
  import CodeAttemptList from './CodeAttemptList.svelte';
  import CodeBindingList from './CodeBindingList.svelte';
  import CodeDiagnosticFilters from './CodeDiagnosticFilters.svelte';
  import { codeKeys } from './codeKeys';
  import { buildCodeDirectory, shortId } from './inventory';
  import { mutationError } from './presentation';
  import {
    diagnosticSections,
    emptyFilterForm,
    type CodeDiagnosticsKind
  } from './sections';

  const retireMutation = useMutation();
  const access = useRole();

  let {
    projectId,
    kind: initialKind = 'attempts',
    allowed
  }: {
    projectId: string;
    kind?: CodeDiagnosticsKind;
    allowed: boolean;
  } = $props();

  let kind = $derived<CodeDiagnosticsKind>(initialKind);

  const viewItems: { value: CodeDiagnosticsKind; label: string }[] = [
    { value: 'attempts', label: diagnosticSections.attempts.label },
    { value: 'bindings', label: diagnosticSections.bindings.label },
    { value: 'refusals', label: diagnosticSections.refusals.label },
    {
      value: 'token-windows',
      label: diagnosticSections['token-windows'].label
    }
  ];

  const section = $derived(diagnosticSections[kind]);
  let filterForm = $state({ ...emptyFilterForm });
  let applied = $state<
    CodeDecisionsQuery &
      CodeRefusalsQuery &
      CodeBindingsQuery &
      CodeAttemptsQuery &
      CodeTokenWindowsQuery
  >({});
  let paging = $state(emptyCursorHistory());
  let error = $state('');
  const client = useQueryClient();

  const filters = $derived({
    ...applied,
    project_id: projectId,
    cursor: paging.cursor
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
  const accounts = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'attempt-eligibility'),
    queryFn: ({ signal }) =>
      collectCursorPages((cursor) =>
        listCodeAccounts(
          { project_id: projectId, cursor, limit: COLLECTION_PAGE_SIZE },
          signal
        )
      ),
    enabled:
      kind === 'attempts' &&
      attempts.data?.items.some((attempt) => attempt.account_id !== null) ===
        true
  }));
  const refRoutes = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'activity-routes'),
    queryFn: ({ signal }) =>
      collectCursorPages((cursor) =>
        listCodeRoutes(
          { project_id: projectId, cursor, limit: COLLECTION_PAGE_SIZE },
          signal
        )
      ),
    enabled: section.filters.route
  }));
  const refAccounts = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'activity-accounts'),
    queryFn: ({ signal }) =>
      collectCursorPages((cursor) =>
        listCodeAccounts(
          { project_id: projectId, cursor, limit: COLLECTION_PAGE_SIZE },
          signal
        )
      ),
    enabled: section.filters.account && kind !== 'attempts'
  }));
  const refKeys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: section.filters.key && access.can('api_keys.read')
  }));

  const decisionAttemptIds = $derived(
    (attempts.data?.items ?? [])
      .filter((attempt) => !attempt.paid_provider_id)
      .map((attempt) => attempt.id)
  );
  const decisions = createQuery(() => {
    const ids = decisionAttemptIds;
    return {
      queryKey: codeKeys.attemptDecisions(projectId, ids),
      queryFn: ({ signal }) =>
        listCodeDecisions(
          {
            project_id: projectId,
            attempt_ids: ids.join(','),
            limit: ids.length
          },
          signal
        ),
      enabled: kind === 'attempts' && ids.length > 0
    };
  });
  const decisionByAttempt = $derived(
    new Map(
      (decisions.data?.items ?? []).map(
        (decision) => [decision.attempt_id, decision] as const
      )
    )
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

  const selected = $derived(
    {
      bindings,
      attempts,
      refusals,
      'token-windows': windows
    }[kind]
  );

  const directory = $derived(
    buildCodeDirectory({
      accounts: accounts.data ?? refAccounts.data,
      routes: refRoutes.data,
      keys: (refKeys.data ?? []).filter((key) => key.project_id === projectId)
    })
  );

  function switchKind(value: string) {
    const next = value as CodeDiagnosticsKind;
    if (next === kind) return;
    kind = next;
    filterForm = { ...emptyFilterForm };
    applied = {};
    paging = emptyCursorHistory();
  }

  function apply(event: SubmitEvent) {
    event.preventDefault();
    applied = {
      ...(kind === 'attempts'
        ? { attempt_id: filterForm.attempt.trim() || undefined }
        : {}),
      ...(section.filters.endUser
        ? { end_user_digest: filterForm.endUser.trim() || undefined }
        : {}),
      ...(section.filters.route
        ? { route_id: filterForm.route.trim() || undefined }
        : {}),
      ...(section.filters.key
        ? { api_key_id: filterForm.key.trim() || undefined }
        : {}),
      ...(section.filters.account
        ? { account_id: filterForm.account.trim() || undefined }
        : {}),
      ...(section.filters.binding
        ? { binding_id: filterForm.binding.trim() || undefined }
        : {})
    };
    resetCursor(paging);
  }

  function clearFilters() {
    filterForm = { ...emptyFilterForm };
    applied = {};
    resetCursor(paging);
  }

  function showConversation(bindingId: string) {
    filterForm = { ...emptyFilterForm, binding: bindingId };
    applied = { binding_id: bindingId };
    paging = emptyCursorHistory();
  }

  function showSource(attemptId: string) {
    filterForm = { ...emptyFilterForm, attempt: attemptId };
    applied = { attempt_id: attemptId };
    paging = emptyCursorHistory();
  }

  async function refresh() {
    await Promise.all([
      selected.refetch(),
      ...(kind === 'attempts' && decisionAttemptIds.length
        ? [decisions.refetch()]
        : []),
      ...(kind === 'attempts' &&
      attempts.data?.items.some((attempt) => attempt.account_id !== null)
        ? [accounts.refetch()]
        : [])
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
    error = '';
    await retireMutation.submit(
      item.id,
      (input, requestId) => retireCodeBinding(input, requestId),
      async (_, current) => {
        notify(
          'Tree permanently retired. Start a fresh conversation to use another eligible account.'
        );
        await client.invalidateQueries(
          { queryKey: codeKeys.root },
          { throwOnError: true }
        );
        if (!current()) return;
      },
      {
        key: item.id,
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Binding retired, but refreshing failed. ${errorMessage(cause)}`
            : mutationError(cause)
      }
    );
    error = retireMutation.error;
  }
</script>

<section class="section diagnostics" aria-label="Code-mode activity">
  <div class="activity-bar">
    <SegmentedRadioGroup
      label="Activity view"
      name="code-activity-view"
      value={kind}
      items={viewItems}
      onChange={switchKind}
    />
    <button
      type="button"
      class="button button-secondary button-sm"
      disabled={selected.isFetching ||
        accounts.isFetching ||
        !!retireMutation.key}
      aria-busy={selected.isFetching}
      onclick={refresh}
    >
      Refresh
    </button>
  </div>

  <p class="section-help">
    Shows routing and accounting metadata only, never prompts, outputs, or
    credentials.
  </p>

  <CodeDiagnosticFilters
    bind:filterForm
    {section}
    {kind}
    routes={refRoutes.data ?? []}
    accounts={accounts.data ?? refAccounts.data ?? []}
    keys={(refKeys.data ?? []).filter((key) => key.project_id === projectId)}
    onApply={apply}
    onClear={clearFilters}
  />

  {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}

  <QueryView
    query={selected}
    loading="Loading activity…"
    updating={selected.isPlaceholderData}
    emptyWhen={!selected.isPlaceholderData && !selected.data?.items.length}
  >
    {#snippet empty()}
      <EmptyState title={`No matching ${section.empty}`}>
        {#if kind === 'attempts' && applied.attempt_id}
          The source attempt may be unavailable under your current project
          access.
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
      />
    {/if}
  </QueryView>

  <CursorPagination
    {...cursorPaginationProps(
      paging,
      selected.isPlaceholderData ? undefined : selected.data?.nextCursor
    )}
    label="Activity pages"
  />
</section>

<style>
  .diagnostics {
    display: grid;
    gap: 1rem;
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
