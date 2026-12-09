<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { cursorPaginationProps, type CursorHistory } from '#lib/listing/pagination.js';

  let {
    pagination,
    query,
    label
  }: {
    pagination: CursorHistory;
    query: {
      data?: { nextCursor?: string | null };
      isError: boolean;
      isFetching: boolean;
      isPlaceholderData: boolean;
      refetch: () => Promise<unknown>;
    };
    label: string;
  } = $props();
</script>

<div class="list-controls">
  <Button small busy={query.isFetching} onclick={() => query.refetch()}>Refresh</Button>
  <CursorPagination
    {...cursorPaginationProps(
      pagination,
      query.isError || query.isFetching || query.isPlaceholderData ? null : query.data?.nextCursor
    )}
    {label}
  />
</div>

<style>
  .list-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 0.65rem;
    margin-top: 0.75rem;
  }
  .list-controls :global(.pagination) {
    margin-top: 0;
  }
</style>
