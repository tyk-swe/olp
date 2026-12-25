<script lang="ts">
  import { onDestroy, tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import { formatTime } from '#lib/format.js';

  let {
    paused = $bindable(false),
    onPausedChange,
    active = true,
    intervalMs,
    refreshing = false,
    refreshDisabled = false,
    lastUpdatedAt = 0,
    onRefresh,
    refreshLabel = 'Refresh',
    pauseLabel = 'Pause updates',
    resumeLabel = 'Resume updates',
    small = false
  }: {
    paused?: boolean;
    onPausedChange?: (paused: boolean) => void;
    active?: boolean;
    intervalMs: number;
    refreshing?: boolean;
    refreshDisabled?: boolean;
    lastUpdatedAt?: number;
    onRefresh: () => void | Promise<unknown>;
    refreshLabel?: string;
    pauseLabel?: string;
    resumeLabel?: string;
    small?: boolean;
  } = $props();

  let announcement = $state('');
  let actionsEl = $state<HTMLDivElement | null>(null);
  let previousActive: boolean | undefined;
  let destroyed = false;

  onDestroy(() => {
    destroyed = true;
  });

  $effect.pre(() => {
    const isActive = active;
    if (previousActive && !isActive && actionsEl) {
      const pauseButton = actionsEl.querySelector<HTMLButtonElement>('[data-live-refresh-toggle]');
      const refreshButton = actionsEl.querySelector<HTMLButtonElement>('[data-live-refresh-trigger]');
      if (pauseButton && document.activeElement === pauseButton && refreshButton && !refreshButton.disabled) {
        refreshButton.focus();
      }
    }
    previousActive = isActive;
  });

  function formatInterval(ms: number): string {
    const seconds = ms / 1000;
    if (seconds === 1) return '1 second';
    return `${Number.isInteger(seconds) ? seconds : seconds.toFixed(1)} seconds`;
  }

  const intervalLabel = $derived(formatInterval(intervalMs));
  const statusSummary = $derived.by(() => {
    const parts: string[] = [];
    if (active) {
      parts.push(paused ? 'Updates paused.' : `Refreshes every ${intervalLabel}.`);
    }
    if (lastUpdatedAt > 0) {
      parts.push(`Last checked ${formatTime(lastUpdatedAt)}.`);
    }
    if (refreshing) {
      parts.push('Checking now…');
    }
    return parts.join(' ');
  });

  function togglePaused() {
    paused = !paused;
    onPausedChange?.(paused);
    announcement = paused ? 'Live updates paused.' : 'Live updates resumed.';
  }

  async function handleRefresh() {
    if (refreshDisabled) return;
    try {
      await onRefresh();
      await tick();
      if (destroyed) return;
      announcement = lastUpdatedAt > 0 ? `Refreshed. Last checked ${formatTime(lastUpdatedAt)}.` : 'Refreshed.';
    } catch {
      if (destroyed) return;
      announcement = 'Refresh failed.';
    }
  }
</script>

<div class="live-refresh">
  {#if statusSummary}
    <p class="inline-status live-refresh-status">{statusSummary}</p>
  {/if}
  <div class="live-refresh-actions" bind:this={actionsEl}>
    {#if active}
      <Button {small} data-live-refresh-toggle="" aria-pressed={paused} onclick={togglePaused}>
        {paused ? resumeLabel : pauseLabel}
      </Button>
    {/if}
    <Button {small} data-live-refresh-trigger="" busy={refreshing} disabled={refreshDisabled} onclick={handleRefresh}>
      {refreshLabel}
    </Button>
  </div>
  <span class="sr-only" role="status">{announcement}</span>
</div>

<style>
  .live-refresh {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 0.75rem;
  }

  .live-refresh-status {
    margin: 0;
  }

  .live-refresh-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
</style>
