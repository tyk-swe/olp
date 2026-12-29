<script module lang="ts">
  export interface LiveRefreshIntervalOption {
    value: number | false;
    label: string;
  }
</script>

<script lang="ts">
  import { onDestroy, tick, untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { formatTime } from '#lib/format.js';

  let {
    paused = $bindable(false),
    onPausedChange,
    active = true,
    intervalMs,
    intervalOptions,
    selectedInterval,
    onIntervalChange,
    pauseReason,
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
    intervalMs?: number;
    intervalOptions?: readonly LiveRefreshIntervalOption[];
    selectedInterval?: number | false;
    onIntervalChange?: (interval: number | false) => void;
    pauseReason?: string;
    refreshing?: boolean;
    refreshDisabled?: boolean;
    lastUpdatedAt?: number;
    onRefresh: () => void | Promise<unknown>;
    refreshLabel?: string;
    pauseLabel?: string;
    resumeLabel?: string;
    small?: boolean;
  } = $props();

  const controlId = $props.id();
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
      const cadenceGroup = actionsEl.querySelector<HTMLElement>('[data-live-refresh-cadence]');
      const refreshButton = actionsEl.querySelector<HTMLButtonElement>('[data-live-refresh-trigger]');
      const activeEl = document.activeElement;
      const focusedDisappearingControl =
        (pauseButton && activeEl === pauseButton) ||
        (cadenceGroup && activeEl instanceof Node && cadenceGroup.contains(activeEl));
      if (focusedDisappearingControl && refreshButton && !refreshButton.disabled) {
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

  function formatSentence(text: string): string {
    const trimmed = text.trim();
    if (!trimmed) return '';
    return /[.!?…]$/.test(trimmed) ? trimmed : `${trimmed}.`;
  }

  function serializeInterval(value: number | false | undefined): string {
    return value === false || value == null ? 'off' : String(value);
  }

  const hasCadenceSelector = $derived(Boolean(intervalOptions?.length && onIntervalChange));
  const cadenceItems = $derived(
    (intervalOptions ?? []).map((option) => ({ value: serializeInterval(option.value), label: option.label }))
  );
  const selectedCadenceValue = $derived(serializeInterval(selectedInterval));
  const effectiveIntervalMs = $derived(
    hasCadenceSelector
      ? typeof selectedInterval === 'number' && selectedInterval > 0
        ? selectedInterval
        : 0
      : (intervalMs ?? 0)
  );
  const normalizedPauseReason = $derived(formatSentence(pauseReason ?? ''));
  let previousPauseReason: string | undefined;
  $effect(() => {
    const reason = normalizedPauseReason;
    const previous = previousPauseReason;
    previousPauseReason = reason;
    if (previous === undefined || previous === reason) return;
    // Keep polling ticks silent and preserve explicit actions such as turning live updates off.
    untrack(() => {
      if (reason) announcement = reason;
      else if (active && !paused && effectiveIntervalMs > 0) {
        announcement = `Refreshes every ${formatInterval(effectiveIntervalMs)}.`;
      } else if (announcement === previous) announcement = '';
    });
  });

  const statusSummary = $derived.by(() => {
    const parts: string[] = [];
    if (normalizedPauseReason) {
      parts.push(normalizedPauseReason);
    } else if (active) {
      if (hasCadenceSelector) {
        if (paused) {
          parts.push('Updates paused.');
        } else if (effectiveIntervalMs > 0) {
          parts.push(`Refreshes every ${formatInterval(effectiveIntervalMs)}.`);
        }
      } else {
        parts.push(paused ? 'Updates paused.' : `Refreshes every ${formatInterval(effectiveIntervalMs)}.`);
      }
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

  function handleIntervalChange(rawValue: string) {
    const option = intervalOptions?.find((item) => serializeInterval(item.value) === rawValue);
    if (!option) return;
    onIntervalChange?.(option.value);
    if (option.value === false) {
      announcement = 'Live updates turned off.';
    } else if (normalizedPauseReason) {
      announcement = normalizedPauseReason;
    } else {
      announcement = `Refreshes every ${formatInterval(option.value)}.`;
    }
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
      {#if hasCadenceSelector}
        <div class="live-refresh-cadence" data-live-refresh-cadence="">
          <SegmentedRadioGroup
            label="Live refresh cadence"
            name={`${controlId}-cadence`}
            hideLabel
            value={selectedCadenceValue}
            items={cadenceItems}
            onChange={handleIntervalChange}
          />
        </div>
      {:else}
        <Button {small} data-live-refresh-toggle="" onclick={togglePaused}>
          {paused ? resumeLabel : pauseLabel}
        </Button>
      {/if}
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

  .live-refresh-cadence {
    display: flex;
    align-items: center;
  }
</style>
