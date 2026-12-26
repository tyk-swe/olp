<script lang="ts">
  import type { Snippet } from 'svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';

  let { name, description, children }: { name: string; description?: string; children: Snippet } = $props();
</script>

<div>
  <h3>{name}</h3>
  {#if description}
    <p class="section-help">
      <TruncatedValue value={description} label={`${name} description`} clampLines={2} copyable={false} />
    </p>
  {/if}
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
    margin: 0;
  }
  small {
    color: var(--foreground-muted);
  }
</style>
