<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    label,
    el = $bindable<HTMLDivElement | undefined>(),
    note,
    children
  }: { label: string; el?: HTMLDivElement; note?: string; children: Snippet } = $props();
</script>

<div class="bulk-bar" role="region" aria-label={label} bind:this={el}>
  <div class="bulk-actions">
    {@render children()}
  </div>
  {#if note}
    <p class="bulk-note muted">{note}</p>
  {/if}
</div>
