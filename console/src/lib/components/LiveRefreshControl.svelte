<script lang="ts">
  import { onDestroy, tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import { formatTime } from '#lib/format.js';

  let {
    paused = $bindable(false),
    onPausedChange,
    intervalMs,
    refreshing = false,
    lastUpdatedAt = 0,
    onRefresh,
    refreshLabel = 'Refresh',
    pauseLabel = 'Pause updates',
    resumeLabel = 'Resume updates',
    small = false
  }: {
    paused?: boolean;
    onPausedChange?: (paused: boolean) => void;
    intervalMs: number;
    refreshing?: boolean;
    lastUpdatedAt?: number;
    onRefresh: () => void | Promise<unknown>;
    refreshLabel?: string;
    pauseLabel?: string;
    resumeLabel?: string;
    small?: boolean;
  } = $props();

  let announcement = $state('');
  let destroyed = false;

  onDestroy(() => {
    destroyed = true;
  });

  function formatInterval(ms: number): string {
    const seconds = ms / 1000;
    if (seconds === 1) return '1 second';
    return `${Number.isInteger(seconds) ? seconds : seconds.toFixed(1)} seconds`;
  }

  const intervalLabel = $derived(formatInterval(intervalMs));
  const statusSummary = $derived(
    `${paused ? 'Updates paused.' : `Refreshes every ${intervalLabel}.`}${
      lastUpdatedAt > 0 ? ` Last checked ${formatTime(lastUpdatedAt)}.` : ''
    }${refreshing ? ' Checking now…' : ''}`
  );

  function togglePaused() {
    paused = !paused;
    onPausedChange?.(paused);
    announcement = paused ? 'Live updates paused.' : 'Live updates resumed.';
  }

  async function handleRefresh() {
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
  <p class="inline-status live-refresh-status">{statusSummary}</p>
  <div class="live-refresh-actions">
    <Button {small} aria-pressed={paused} onclick={togglePaused}>
      {paused ? resumeLabel : pauseLabel}
    </Button>
    <Button {small} busy={refreshing} onclick={handleRefresh}>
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
