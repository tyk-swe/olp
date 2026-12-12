<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  let {
    canManage,
    busy,
    refreshPending,
    selectedCount,
    failedCount,
    status,
    failures,
    onValidate,
    onRetryFailed,
    onRetryRefresh,
    onStop
  }: {
    canManage: boolean;
    busy: boolean;
    refreshPending: boolean;
    selectedCount: number;
    failedCount: number;
    status: string;
    failures: string[];
    onValidate: () => void;
    onRetryFailed: () => void;
    onRetryRefresh: () => void;
    onStop: () => void;
  } = $props();
</script>

<div class="form-actions">
  {#if canManage}<Button variant="primary" disabled={busy || refreshPending || !selectedCount} onclick={onValidate}>
      Validate {selectedCount} selected models
    </Button>{/if}
  {#if failedCount && !busy && !refreshPending}<Button onclick={onRetryFailed}>
      Retry {failedCount} failed models
    </Button>{/if}
  {#if refreshPending && !busy}<Button onclick={onRetryRefresh}>Retry refresh</Button>{/if}
  {#if busy}<Button onclick={onStop}>Stop validation</Button>{/if}
</div>
{#if status}<p class="status" role="status">{status}</p>{/if}
{#if failures.length}<ul class="inline-problem" role="alert">
    {#each failures as failure (failure)}<li>
        {failure}
      </li>{/each}
  </ul>{/if}

<style>
  .status {
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
</style>
