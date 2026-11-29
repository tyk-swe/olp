<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    title,
    actions,
    children
  }: { title: string; actions?: Snippet; children: Snippet } = $props();
</script>

<article class="card stack-card">
  <div class="heading">
    <h3>{title}</h3>
    {#if actions}<div class="page-actions">{@render actions()}</div>{/if}
  </div>
  {@render children()}
</article>

<style>
  article {
    margin-top: 0;
    overflow-wrap: anywhere;
  }
  .heading {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight) var(--space);
  }
  article :global(.detail-list) {
    margin-top: 0;
  }
</style>
