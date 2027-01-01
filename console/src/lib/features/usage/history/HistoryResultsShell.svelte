<script lang="ts" generics="Row">
  import type { Snippet } from 'svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import type { RequestListState } from '#lib/features/usage/history/requestListState.js';
  import type { RequestPollInterval } from '#lib/domain/requests/api.js';
  import { HISTORY_POLL_OPTIONS, normalizePollInterval } from './historyListHelpers.js';

  type Column =
    | string
    | {
        label: string;
        num?: boolean;
        hidden?: boolean;
        class?: string;
        sort?: 'ascending' | 'descending' | 'none' | 'other';
        header?: Snippet;
      };

  let {
    query,
    listState,
    queryProblem,
    pollInterval,
    onPollChange,
    onRefresh,
    countText,
    key,
    label,
    pagesLabel,
    loading,
    columns,
    caption,
    emptyTitle,
    emptyText,
    failureFallback,
    toolbarActions,
    afterToolbar,
    row,
    mobileHeading,
    mobileFacts,
    mobileActions
  }: {
    query: CreateQueryResult<CursorPage<Row>>;
    listState: RequestListState;
    queryProblem: string | null;
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
    onRefresh?: () => Promise<unknown>;
    countText: string | ((count: number) => string);
    key: (row: Row, index: number) => string | number;
    label: string;
    pagesLabel: string;
    loading: string;
    columns: readonly Column[];
    caption: string;
    emptyTitle: string;
    emptyText: string;
    failureFallback: string;
    toolbarActions?: Snippet;
    afterToolbar?: Snippet;
    row: Snippet<[Row, number]>;
    mobileHeading: Snippet<[Row]>;
    mobileFacts: Snippet<[Row]>;
    mobileActions: Snippet<[Row]>;
  } = $props();

  const empty = $derived(query.data?.items.length === 0 && listState.history.length === 0);
  const resultsShown = $derived(!query.isPending && !query.isError && !empty);
  const pollPaused = $derived(pollInterval !== false && Boolean(listState.cursor));

  async function refresh() {
    if (onRefresh) {
      await onRefresh();
      return;
    }
    await query.refetch();
  }

  function handlePollChange(interval: number | false) {
    onPollChange(normalizePollInterval(interval));
  }
</script>

{#if !queryProblem}
  <div class="toolbar">
    <p class="muted" aria-live="polite">
      {#if query.data}
        {typeof countText === 'function' ? countText(query.data.items.length) : countText}
      {/if}
    </p>
    <div class="page-actions">
      <LiveRefreshControl
        small
        intervalOptions={HISTORY_POLL_OPTIONS}
        selectedInterval={pollInterval}
        onIntervalChange={handlePollChange}
        pauseReason={pollPaused ? 'Live paused on older page' : undefined}
        refreshing={query.isFetching}
        lastUpdatedAt={query.dataUpdatedAt}
        onRefresh={refresh}
      />
      {#if toolbarActions}
        {@render toolbarActions()}
      {/if}
    </div>
  </div>
  {#if afterToolbar}
    {@render afterToolbar()}
  {/if}

  <div class="desktop-results">
    <QueryTable
      {query}
      rows={query.data?.items}
      {key}
      {label}
      {loading}
      {columns}
      {caption}
      {emptyTitle}
      {emptyText}
      emptyWhen={empty}
      failure={errorMessage(query.error, failureFallback)}
      retryLabel="Try again"
      busy={query.isPlaceholderData}
      {row}
    />
  </div>

  {#if resultsShown}
    <ul class="mobile-results" aria-label={label}>
      {#each query.data?.items ?? [] as item, index (key(item, index))}
        <li class="card">
          <div class="mobile-result-heading">
            {@render mobileHeading(item)}
          </div>
          <dl class="fact-grid fact-grid-2">
            {@render mobileFacts(item)}
          </dl>
          <div class="mobile-card-actions">
            {@render mobileActions(item)}
          </div>
        </li>
      {/each}
    </ul>
    <CursorPagination
      {...cursorPaginationProps(listState, query.isPlaceholderData ? null : query.data?.nextCursor)}
      label={pagesLabel}
    />
  {/if}
{/if}

<style>
  .mobile-results {
    display: none;
  }
  .mobile-results li {
    padding: var(--pad-card);
  }
  .mobile-result-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .mobile-result-heading :global(strong),
  .mobile-result-heading :global(small) {
    display: block;
  }
  .mobile-result-heading :global(strong) {
    overflow-wrap: anywhere;
  }
  .mobile-result-heading :global(small) {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
  .mobile-card-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    margin-top: var(--space);
  }
  .mobile-card-actions :global(.button) {
    flex: 1 1 8rem;
  }
  .mobile-results dl {
    --fact-dd-gap: 0.15rem;
  }
  @media (max-width: 40rem) {
    .desktop-results :global(.scroll-table) {
      display: none;
    }
    .mobile-results {
      display: grid;
      gap: 0.75rem;
      margin-top: var(--space);
    }
  }
</style>
