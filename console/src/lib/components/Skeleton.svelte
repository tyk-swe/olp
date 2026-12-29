<script lang="ts">
  let {
    label,
    rows,
    inline = false,
    silent = false
  }: { label: string; rows?: number; inline?: boolean; silent?: boolean } = $props();
  const count = $derived(rows ?? (inline ? 1 : 5));
</script>

<div
  class={['skeleton', inline && 'inline']}
  role={silent ? undefined : 'status'}
  aria-hidden={silent ? 'true' : undefined}
>
  {#if !silent}<span class="sr-only">{label}</span>{/if}
  {#each { length: count }, row (row)}
    <span class="bar" aria-hidden="true"></span>
  {/each}
</div>

<style>
  .skeleton {
    display: grid;
    gap: 0.875rem;
    padding: var(--pad-card) 0;
    animation: reveal 160ms var(--ease-out) 150ms backwards;
  }

  .skeleton.inline {
    display: inline-flex;
    align-items: center;
    min-height: var(--control-height-sm);
    width: 100%;
    max-width: 14rem;
    padding: 0;
  }

  .skeleton.inline .bar {
    width: 100%;
  }

  .bar {
    height: 0.875rem;
    border-radius: var(--radius-pill);
    background: var(--surface-hover);
    animation: pulse 1.4s var(--ease-in-out) infinite alternate;
  }

  .bar:nth-of-type(3n) {
    width: 82%;
  }

  .bar:nth-of-type(3n + 1) {
    width: 64%;
  }

  @keyframes reveal {
    from {
      opacity: 0;
    }
  }

  @keyframes pulse {
    to {
      opacity: 0.5;
    }
  }

  @media (forced-colors: active) {
    .bar {
      border: 1px solid CanvasText;
    }
  }
</style>
