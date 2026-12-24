<script lang="ts">
  import type { Snippet } from 'svelte';
  import { errorMessage } from '#lib/management/http.js';
  import Callout from './Callout.svelte';
  import Button from './Button.svelte';

  let {
    query,
    title,
    message,
    retryLabel = 'Retry',
    onRetry,
    secondaryActions
  }: {
    query: { isError: boolean; error: unknown; isFetching?: boolean; refetch: () => Promise<unknown> };
    title?: string;
    message?: string;
    retryLabel?: string;
    onRetry?: () => unknown;
    secondaryActions?: Snippet;
  } = $props();
</script>

{#if query.isError}
  <Callout tone="danger" {title}>
    {message ?? errorMessage(query.error)}
    {#snippet actions()}
      <Button
        small
        busy={Boolean(query.isFetching)}
        disabled={Boolean(query.isFetching)}
        onclick={() => (onRetry ? onRetry() : query.refetch())}
      >
        {retryLabel}
      </Button>
      {@render secondaryActions?.()}
    {/snippet}
  </Callout>
{/if}
