<script lang="ts">
  let {
    page,
    hasPrevious,
    hasNext,
    onPrevious,
    onNext,
    label = 'Result pages'
  }: {
    page: number;
    hasPrevious: boolean;
    hasNext: boolean;
    onPrevious: () => void;
    onNext: () => void;
    label?: string;
  } = $props();
</script>

<nav class="pagination" aria-label={label}>
  <button
    class="button button-secondary button-sm"
    type="button"
    onclick={onPrevious}
    disabled={!hasPrevious}
  >
    Previous
  </button>
  <span aria-live="polite" aria-atomic="true">Page {page}</span>
  <button
    class="button button-secondary button-sm"
    type="button"
    onclick={onNext}
    disabled={!hasNext}
  >
    Next
  </button>
</nav>

<style>
  .pagination {
    display: flex;
    flex-wrap: wrap;
    min-height: var(--control-height);
    align-items: center;
    justify-content: flex-end;
    gap: 0.65rem;
    margin-top: 0.75rem;
  }
  .pagination span {
    min-width: 4rem;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    font-variant-numeric: tabular-nums;
    text-align: center;
  }
  @media (max-width: 36rem) {
    .pagination {
      justify-content: space-between;
      gap: 0.35rem;
    }
  }
</style>
