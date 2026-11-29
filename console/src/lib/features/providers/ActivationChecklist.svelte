<script lang="ts">
  import NavIcon from '#lib/components/NavIcon.svelte';

  let { items }: { items: readonly { label: string; done: boolean }[] } =
    $props();
</script>

<ol class="checklist" aria-label="Provider activation requirements">
  {#each items as item, index (item.label)}
    <li class:done={item.done}>
      <span class="mark" aria-hidden="true">
        {#if item.done}<NavIcon name="check" size={14} />{:else}{index + 1}{/if}
      </span>
      <span>
        {item.label}{#if item.done}<span class="sr-only">, done</span>{/if}
      </span>
    </li>
  {/each}
</ol>

<style>
  .checklist {
    display: grid;
    gap: 0.5rem;
    color: var(--foreground-muted);
  }

  li {
    display: flex;
    align-items: center;
    gap: 0.625rem;
  }

  .mark {
    display: grid;
    width: 1.5rem;
    height: 1.5rem;
    flex: none;
    place-items: center;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }

  .done {
    color: var(--foreground);
  }

  .done .mark {
    border-color: transparent;
    background: var(--success-soft);
    color: var(--success);
  }
</style>
