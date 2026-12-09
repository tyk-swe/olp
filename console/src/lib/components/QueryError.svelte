<script lang="ts">
  import { errorMessage } from '#lib/management/http.js';
  import Callout from './Callout.svelte';
  import Button from './Button.svelte';

  let {
    query,
    title,
    message,
    retryLabel = 'Retry'
  }: {
    query: { isError: boolean; error: unknown; refetch: () => Promise<unknown> };
    title?: string;
    message?: string;
    retryLabel?: string;
  } = $props();
</script>

{#if query.isError}
  <Callout tone="danger" {title}>
    {message ?? errorMessage(query.error)}
    {#snippet actions()}<Button small onclick={() => query.refetch()}>{retryLabel}</Button>{/snippet}
  </Callout>
{/if}
