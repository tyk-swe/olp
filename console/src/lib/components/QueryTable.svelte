<script lang="ts" generics="Row">
  import type { Snippet } from 'svelte';
  import { cursorPaginationProps, type CursorHistory } from '#lib/listing/pagination.js';
  import QueryView from './QueryView.svelte';
  import ScrollTable from './ScrollTable.svelte';
  import EmptyState from './EmptyState.svelte';
  import CursorPagination from './CursorPagination.svelte';

  type Column = string | { label: string; num?: boolean; hidden?: boolean };

  let {
    query,
    rows,
    key,
    label,
    loading,
    columns,
    caption,
    emptyTitle,
    emptyText,
    emptyAction,
    emptyWhen,
    pages,
    errorTitle,
    failure,
    retryLabel,
    keepOnRefreshError,
    busy,
    updating,
    compact,
    row
  }: {
    query: {
      isPending: boolean;
      isError: boolean;
      isFetching: boolean;
      isPlaceholderData?: boolean;
      isRefetchError?: boolean;
      error: unknown;
      refetch: () => Promise<unknown>;
    };
    rows: readonly Row[] | undefined;
    key: (row: Row) => string | number;
    label: string;
    loading: string;
    columns: readonly Column[];
    caption?: string;
    emptyTitle: string;
    emptyText?: string;
    emptyAction?: Snippet;
    emptyWhen?: boolean;
    pages?: {
      state: CursorHistory;
      next: string | null | undefined;
      label: string;
      onPageChange?: () => void;
      always?: boolean;
      refresh?: boolean;
    };
    errorTitle?: string;
    failure?: string;
    retryLabel?: string;
    keepOnRefreshError?: boolean;
    busy?: boolean;
    updating?: boolean;
    compact?: boolean;
    row: Snippet<[Row, number]>;
  } = $props();
</script>

{#snippet text()}{emptyText}{/snippet}

<QueryView
  {query}
  {loading}
  {errorTitle}
  {failure}
  {retryLabel}
  {keepOnRefreshError}
  {compact}
  updating={updating ?? busy ?? query.isFetching}
  emptyWhen={emptyWhen ?? (!query.isPlaceholderData && !rows?.length)}
>
  {#snippet empty()}<EmptyState
      title={emptyTitle}
      action={emptyAction}
      children={emptyText ? text : undefined}
    />{/snippet}
  <ScrollTable {label} busy={busy ?? query.isFetching}>
    <table class="data-table">
      {#if caption}<caption class="sr-only">{caption}</caption>{/if}
      <thead>
        <tr>
          {#each columns as column, index (index)}
            {@const {
              label,
              num = false,
              hidden = false
            } = typeof column === 'string' ? { label: column, num: false, hidden: false } : column}
            <th scope="col" class:num>
              {#if hidden}<span class="sr-only">{label}</span>{:else}{label}{/if}
            </th>
          {/each}
        </tr>
      </thead>
      <tbody>
        {#each rows ?? [] as item, index (key(item))}
          <tr>{@render row(item, index)}</tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>
{#if pages && (pages.always || pages.refresh || (!query.isPending && !query.isError))}
  <CursorPagination
    {...cursorPaginationProps(
      pages.state,
      query.isPlaceholderData || (pages.refresh && (query.isError || query.isFetching)) ? null : pages.next,
      pages.onPageChange
    )}
    onRefresh={pages.refresh ? () => query.refetch() : undefined}
    refreshing={query.isFetching}
    label={pages.label}
  />
{/if}
