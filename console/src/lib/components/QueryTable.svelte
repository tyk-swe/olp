<script lang="ts" generics="Row">
  import type { Snippet } from 'svelte';
  import { untrack } from 'svelte';
  import { formatFilterStatus, type ItemLabel } from '#lib/listing/filterStatus.js';
  import { cursorPaginationProps, type CursorHistory } from '#lib/listing/pagination.js';
  import QueryView from './QueryView.svelte';
  import ScrollTable from './ScrollTable.svelte';
  import EmptyState from './EmptyState.svelte';
  import CursorPagination from './CursorPagination.svelte';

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
    rows,
    key,
    label,
    loading = 'Loading…',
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
    resultStatus,
    filtering,
    itemLabel,
    statusPending = false,
    table = $bindable<HTMLTableElement | undefined>(),
    tableClass,
    wrapperClass,
    rowClass,
    rowId,
    before,
    after,
    row,
    detail
  }: {
    query?: {
      isPending: boolean;
      isError: boolean;
      isFetching: boolean;
      isPlaceholderData?: boolean;
      isRefetchError?: boolean;
      error: unknown;
      refetch: () => Promise<unknown>;
    };
    rows: readonly Row[] | undefined;
    key: (row: Row, index: number) => string | number;
    label: string;
    loading?: string;
    columns: readonly Column[];
    caption?: string;
    emptyTitle?: string;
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
      hasPrevious?: boolean;
      hasNext?: boolean;
    };
    errorTitle?: string;
    failure?: string;
    retryLabel?: string;
    keepOnRefreshError?: boolean;
    busy?: boolean;
    updating?: boolean;
    compact?: boolean;
    resultStatus?: string;
    filtering?: boolean;
    itemLabel?: ItemLabel;
    statusPending?: boolean;
    table?: HTMLTableElement;
    tableClass?: string;
    wrapperClass?: string;
    rowClass?: string | ((row: Row, index: number) => string | false | null | undefined);
    rowId?: (row: Row, index: number) => string | undefined;
    before?: Snippet;
    after?: Snippet;
    row: Snippet<[Row, number]>;
    detail?: Snippet<[Row, number]>;
  } = $props();

  function classForRow(item: Row, index: number): string | undefined {
    if (!rowClass) return undefined;
    const value = typeof rowClass === 'function' ? rowClass(item, index) : rowClass;
    return value || undefined;
  }

  let hasFiltered = $state(false);
  $effect(() => {
    if (filtering && !untrack(() => hasFiltered)) {
      hasFiltered = true;
    }
  });

  const showResultStatus = $derived(resultStatus !== undefined || filtering !== undefined);

  const suppressResultStatus = $derived(
    Boolean(
      statusPending ||
      (query &&
        (query.isPending || query.isError || query.isPlaceholderData || query.isFetching || updating || busy)) ||
      (!query && (updating || busy))
    )
  );

  const paginated = $derived(Boolean(pages && (pages.next || pages.state.cursor || pages.state.history.length > 0)));

  const effectiveResultStatus = $derived.by(() => {
    if (resultStatus !== undefined) return resultStatus;
    if (filtering === undefined || rows === undefined) return '';
    if (!filtering && !hasFiltered) return '';
    return formatFilterStatus({ count: rows.length, filtering, itemLabel, paginated, emptyMessage: emptyTitle });
  });
</script>

{#snippet text()}{emptyText}{/snippet}

{#snippet scrollTable()}
  <ScrollTable {label} busy={busy ?? query?.isFetching}>
    <table class={['data-table', tableClass]} bind:this={table}>
      <caption class="sr-only">{caption ?? label}</caption>
      <thead>
        <tr>
          {#each columns as column, index (index)}
            {@const col = typeof column === 'string' ? { label: column } : column}
            <th scope="col" class={[col.num && 'num', col.class]} aria-sort={col.sort}>
              {#if col.header}
                {@render col.header()}
              {:else if col.hidden}
                <span class="sr-only">{col.label}</span>
              {:else}
                {col.label}
              {/if}
            </th>
          {/each}
        </tr>
      </thead>
      <tbody>
        {#each rows ?? [] as item, index (key(item, index))}
          <tr id={rowId?.(item, index)} class={classForRow(item, index)}>{@render row(item, index)}</tr>
          {#if detail}{@render detail(item, index)}{/if}
        {/each}
      </tbody>
    </table>
  </ScrollTable>
{/snippet}

{#snippet tableContent()}
  {#if before}{@render before()}{/if}
  {#if wrapperClass}
    <div class={wrapperClass}>
      {@render scrollTable()}
    </div>
  {:else}
    {@render scrollTable()}
  {/if}
  {#if after}{@render after()}{/if}
{/snippet}

{#if showResultStatus}
  <p class="sr-only" role="status" aria-atomic="true">{suppressResultStatus ? '' : effectiveResultStatus}</p>
{/if}

{#if query}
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
    {#snippet empty()}
      {#if emptyTitle}
        <EmptyState title={emptyTitle} action={emptyAction} children={emptyText ? text : undefined} />
      {/if}
    {/snippet}
    {@render tableContent()}
  </QueryView>
  {#if pages && (pages.always || pages.refresh || (!query.isPending && !query.isError))}
    {@const basePages = cursorPaginationProps(
      pages.state,
      query.isPlaceholderData || (pages.refresh && (query.isError || query.isFetching)) ? null : pages.next,
      pages.onPageChange
    )}
    <CursorPagination
      {...basePages}
      hasPrevious={pages.hasPrevious ?? basePages.hasPrevious}
      hasNext={pages.hasNext ?? basePages.hasNext}
      onRefresh={pages.refresh ? () => query.refetch() : undefined}
      refreshing={query.isFetching}
      label={pages.label}
    />
  {/if}
{:else if (emptyWhen ?? !rows?.length) && emptyTitle}
  <EmptyState title={emptyTitle} action={emptyAction} children={emptyText ? text : undefined} />
{:else}
  {@render tableContent()}
{/if}
