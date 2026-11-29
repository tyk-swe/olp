<script lang="ts">
  let { label, rows = 5 }: { label: string; rows?: number } = $props();
</script>

<div class="skeleton" role="status">
  <span class="sr-only">{label}</span>
  {#each { length: rows }, row (row)}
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
