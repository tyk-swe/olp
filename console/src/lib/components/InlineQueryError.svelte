<script lang="ts">
  import { errorMessage } from '#lib/management/http.js';
  import Button from './Button.svelte';

  let {
    query,
    message,
    retryLabel = 'Retry'
  }: {
    query: { isError: boolean; error: unknown; isFetching?: boolean; refetch: () => Promise<unknown> };
    message?: string;
    retryLabel?: string;
  } = $props();
</script>

{#if query.isError}
  <div class="inline-query-error" role="alert">
    <span class="message">{message ?? errorMessage(query.error)}</span>
    <Button small busy={Boolean(query.isFetching)} disabled={Boolean(query.isFetching)} onclick={() => query.refetch()}>
      {retryLabel}
    </Button>
  </div>
{/if}

<style>
  .inline-query-error {
    display: flex;
    min-width: 0;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem 0.5rem;
    padding: 0.375rem 0.5rem;
    border-radius: var(--radius-field);
    background: var(--danger-soft);
    color: var(--danger);
    font-size: var(--text-control-sm);
    line-height: 1.4;
  }

  .message {
    min-width: 0;
    flex: 1 1 10rem;
    overflow-wrap: anywhere;
  }

  @media (forced-colors: active) {
    .inline-query-error {
      border: 1px solid CanvasText;
    }
  }
</style>
