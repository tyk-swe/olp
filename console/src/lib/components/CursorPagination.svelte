<script lang="ts">
  import Button from './Button.svelte';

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
  <Button small onclick={onPrevious} disabled={!hasPrevious}>Previous</Button>
  <span aria-live="polite" aria-atomic="true">Page {page}</span>
  <Button small onclick={onNext} disabled={!hasNext}>Next</Button>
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
