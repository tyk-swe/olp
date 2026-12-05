<script lang="ts">
  let {
    message,
    flush = false,
    full = false
  }: {
    message: string | undefined;
    flush?: boolean;
    full?: boolean;
  } = $props();
</script>

{#if message}
  <p
    class="inline-problem"
    class:flush
    class:full
    role="alert"
    tabindex="-1"
    data-error-summary
  >
    {message}
  </p>
{/if}

<style>
  .inline-problem.flush.flush {
    margin: 0;
  }

  .inline-problem.full.full {
    grid-column: 1 / -1;
  }
</style>
