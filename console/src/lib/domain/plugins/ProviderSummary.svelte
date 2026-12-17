<script lang="ts">
  import type { Snippet } from 'svelte';

  let { name, description, children }: { name: string; description?: string; children: Snippet } = $props();
</script>

<div>
  <h3>{name}</h3>
  {#if description}<p class="section-help" title={description}>{description}</p>{/if}
  <small>{@render children()}</small>
</div>

<style>
  div {
    flex: 1 1 16rem;
    min-width: 0;
  }
  h3 {
    font-weight: 600;
  }
  p {
    display: -webkit-box;
    line-clamp: 2;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  small {
    color: var(--foreground-muted);
  }
</style>
