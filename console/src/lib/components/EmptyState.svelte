<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    title,
    children,
    action
  }: { title: string; children?: Snippet; action?: Snippet } = $props();
</script>

<div class="empty">
  <h2>{title}</h2>
  {#if children}<p>{@render children()}</p>{/if}
  {#if action}<div class="action">{@render action()}</div>{/if}
</div>

<style>
  .empty {
    display: grid;
    justify-items: center;
    gap: 0.375rem;
    padding: clamp(2rem, 6vw, 3rem) 1.5rem;
    text-align: center;
  }

  h2 {
    font-size: var(--text-body);
    font-weight: 600;
    letter-spacing: -0.01em;
  }

  p {
    max-width: 32rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .action {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.5rem;
    margin-top: 0.75rem;
  }
</style>
