<script lang="ts">
  import type { Snippet } from 'svelte';
  import { focusErrorSummary } from '#lib/editing/focusError.js';

  let {
    message,
    flush = false,
    full = false,
    focus = false,
    children
  }: {
    message: string | null | undefined;
    flush?: boolean;
    full?: boolean;
    focus?: boolean;
    children?: Snippet;
  } = $props();

  function maybeFocus(node: HTMLElement, enabled: boolean) {
    let cleanup = enabled ? focusErrorSummary(node) : undefined;
    return {
      update(next: boolean) {
        if (next === enabled) return;
        enabled = next;
        cleanup?.destroy();
        cleanup = enabled ? focusErrorSummary(node) : undefined;
      },
      destroy() {
        cleanup?.destroy();
      }
    };
  }
</script>

{#if message}
  {#if children}
    <div
      class="inline-problem"
      class:flush
      class:full
      role="alert"
      tabindex="-1"
      data-error-summary
      use:maybeFocus={focus}
    >
      {message}
      {@render children()}
    </div>
  {:else}
    <p
      class="inline-problem"
      class:flush
      class:full
      role="alert"
      tabindex="-1"
      data-error-summary
      use:maybeFocus={focus}
    >
      {message}
    </p>
  {/if}
{/if}

<style>
  .inline-problem.flush.flush {
    margin: 0;
  }

  .inline-problem.full.full {
    grid-column: 1 / -1;
  }
</style>
