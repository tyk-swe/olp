<script lang="ts">
  import type { Snippet } from 'svelte';
  import { errorMessage } from '#lib/management/http.js';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';

  let {
    query,
    loading,
    failure,
    errorTitle,
    retryLabel = 'Retry',
    updating = false,
    keepOnRefreshError = false,
    compact = false,
    emptyWhen,
    empty,
    children
  }: {
    query: {
      isPending: boolean;
      isError: boolean;
      isRefetchError?: boolean;
      error: unknown;
      refetch: () => Promise<unknown>;
    };
    loading: string;
    failure?: string;
    errorTitle?: string;
    retryLabel?: string;
    updating?: boolean;
    keepOnRefreshError?: boolean;
    compact?: boolean;
    emptyWhen?: boolean;
    empty?: Snippet;
    children: Snippet;
  } = $props();

  const stale = $derived(keepOnRefreshError && query.isRefetchError === true);
</script>

{#snippet problem(title: string | undefined)}
  <Callout tone="danger" {title}>
    {failure ?? errorMessage(query.error)}
    {#snippet actions()}<button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => query.refetch()}
      >
        {retryLabel}
      </button>{/snippet}
  </Callout>
{/snippet}

{#if query.isPending}
  <Skeleton label={loading} rows={compact ? 2 : 5} />
{:else if query.isError && !stale}
  {@render problem(errorTitle)}
{:else}
  {#if stale}
    {@render problem('This didn’t refresh')}
  {/if}
  {#if emptyWhen && empty}
    {@render empty()}
  {:else}
    {#if updating}
      <div class="updating-anchor">
        <p class="updating" role="status">Updating…</p>
      </div>
    {/if}
    {@render children()}
  {/if}
{/if}

<style>
  .updating-anchor {
    position: relative;
    z-index: 5;
    height: 0;
  }

  .updating {
    position: absolute;
    top: 0.375rem;
    right: 0.375rem;
    padding: 0.125rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-raised);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    pointer-events: none;
    animation: reveal 160ms var(--ease-out) 400ms backwards;
  }

  @keyframes reveal {
    from {
      opacity: 0;
    }
  }
</style>
