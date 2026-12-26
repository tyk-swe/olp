<script lang="ts">
  import type { ClassValue } from 'svelte/elements';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import InfoPopover from '#lib/components/InfoPopover.svelte';

  let {
    value,
    display,
    label = 'Full value',
    mono = false,
    valueMono,
    copyable = true,
    ellipsis = false,
    clampLines,
    class: className
  }: {
    value: string;
    display?: string;
    label?: string;
    mono?: boolean;
    valueMono?: boolean;
    copyable?: boolean;
    ellipsis?: boolean;
    clampLines?: number;
    class?: ClassValue;
  } = $props();

  const shown = $derived(display ?? value);
  const fullMono = $derived(valueMono ?? mono);
</script>

<InfoPopover
  {label}
  class={['truncated-trigger', ellipsis && 'is-ellipsis', clampLines && 'is-clamped', className]}
  panelClass="truncated-panel"
>
  {#snippet trigger()}
    {#if mono}
      <code
        class="truncated-display"
        class:is-ellipsis={ellipsis}
        class:is-clamped={Boolean(clampLines)}
        style={clampLines ? `--clamp-lines: ${clampLines}` : undefined}
      >
        {shown}
      </code>
    {:else}
      <span
        class="truncated-display"
        class:is-ellipsis={ellipsis}
        class:is-clamped={Boolean(clampLines)}
        style={clampLines ? `--clamp-lines: ${clampLines}` : undefined}
      >
        {shown}
      </span>
    {/if}
  {/snippet}

  <div class="truncated-content">
    {#if fullMono}
      <code class="truncated-full">{value}</code>
    {:else}
      <p class="truncated-full">{value}</p>
    {/if}
    {#if copyable}
      <div class="truncated-actions">
        <CopyButton {value} label="Copy" context={label} class="button button-secondary button-sm" />
      </div>
    {/if}
  </div>
</InfoPopover>

<style>
  :global(.truncated-trigger) {
    text-decoration: underline dotted var(--border-selected);
    text-underline-offset: 0.18em;
  }

  :global(.truncated-trigger.is-ellipsis) {
    min-width: 0;
    overflow: hidden;
  }

  :global(.truncated-trigger.is-clamped) {
    display: inline-block;
    width: 100%;
    text-decoration: none;
  }

  .truncated-display {
    min-width: 0;
  }

  .truncated-display.is-ellipsis {
    display: block;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .truncated-display.is-clamped {
    display: -webkit-box;
    line-clamp: var(--clamp-lines, 2);
    -webkit-line-clamp: var(--clamp-lines, 2);
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .truncated-content {
    display: grid;
    gap: 0.5rem;
    min-width: 0;
  }

  .truncated-full {
    margin: 0;
    color: var(--foreground);
    overflow-wrap: anywhere;
    user-select: all;
  }

  code.truncated-full {
    font-size: var(--text-caption);
  }

  .truncated-actions {
    display: flex;
    justify-content: flex-start;
  }
</style>
