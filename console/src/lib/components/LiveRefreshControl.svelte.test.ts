import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { findButton, mountWithState } from '#test/mount.js';
import LiveRefreshControl from './LiveRefreshControl.svelte';

describe('LiveRefreshControl', () => {
  it('renders pause toggle with aria-pressed, refresh button with busy, non-live visual status, and mounted status region', () => {
    const props = $state({
      paused: false,
      intervalMs: 15_000,
      refreshing: false,
      lastUpdatedAt: Date.UTC(2026, 0, 1, 12, 0, 0),
      onRefresh: vi.fn()
    });
    const { target } = mountWithState(LiveRefreshControl, props);

    const toggle = findButton(target, 'Pause updates');
    const refresh = findButton(target, 'Refresh');
    const visualStatus = target.querySelector('.inline-status');
    const liveRegion = target.querySelector('[role="status"]');

    expect(toggle).toBeDefined();
    expect(toggle?.getAttribute('aria-pressed')).toBe('false');
    expect(refresh).toBeDefined();
    expect(refresh?.hasAttribute('aria-busy')).toBe(false);

    expect(visualStatus?.textContent).toContain('Refreshes every 15 seconds.');
    expect(visualStatus?.textContent).toContain('Last checked');
    expect(visualStatus?.hasAttribute('aria-live')).toBe(false);
    expect(visualStatus?.hasAttribute('role')).toBe(false);

    expect(liveRegion).not.toBeNull();
    expect(liveRegion?.textContent).toBe('');
    expect(liveRegion?.getAttribute('aria-live')).not.toBe('assertive');
  });

  it('toggles pause and resume state, updates aria-pressed, and announces each user action', () => {
    const onPausedChange = vi.fn();
    const props = $state({ paused: false, onPausedChange, intervalMs: 15_000, refreshing: false, onRefresh: vi.fn() });
    const { target } = mountWithState(LiveRefreshControl, props);

    const visualStatus = target.querySelector('.inline-status')!;
    const liveRegion = target.querySelector('[role="status"]')!;

    const pauseButton = findButton(target, 'Pause updates')!;
    pauseButton.click();
    flushSync();

    expect(onPausedChange).toHaveBeenLastCalledWith(true);
    expect(pauseButton.textContent?.trim()).toBe('Resume updates');
    expect(pauseButton.getAttribute('aria-pressed')).toBe('true');
    expect(visualStatus.textContent).toContain('Updates paused.');
    expect(liveRegion.textContent).toBe('Live updates paused.');

    pauseButton.click();
    flushSync();

    expect(onPausedChange).toHaveBeenLastCalledWith(false);
    expect(pauseButton.textContent?.trim()).toBe('Pause updates');
    expect(pauseButton.getAttribute('aria-pressed')).toBe('false');
    expect(visualStatus.textContent).toContain('Refreshes every 15 seconds.');
    expect(liveRegion.textContent).toBe('Live updates resumed.');
  });

  it('dispatches manual refresh, honors busy state, and announces completion once', async () => {
    let resolveRefresh!: () => void;
    const onRefresh = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveRefresh = resolve;
        })
    );
    const props = $state({
      paused: false,
      intervalMs: 3_000,
      refreshing: false,
      lastUpdatedAt: 0,
      refreshLabel: 'Refresh logs',
      onRefresh
    });
    const { target } = mountWithState(LiveRefreshControl, props);

    const refreshButton = findButton(target, 'Refresh logs')!;
    const liveRegion = target.querySelector('[role="status"]')!;

    refreshButton.click();
    props.refreshing = true;
    flushSync();

    expect(onRefresh).toHaveBeenCalledOnce();
    expect(refreshButton.getAttribute('aria-busy')).toBe('true');
    expect(refreshButton.getAttribute('aria-disabled')).toBe('true');
    expect(liveRegion.textContent).toBe('');

    // Clicking while busy should not dispatch another refresh.
    refreshButton.click();
    flushSync();
    expect(onRefresh).toHaveBeenCalledOnce();

    props.lastUpdatedAt = Date.UTC(2026, 0, 1, 12, 30, 0);
    props.refreshing = false;
    resolveRefresh();
    await vi.waitFor(() => {
      expect(liveRegion.textContent).toContain('Refreshed. Last checked');
    });
  });

  it('keeps role="status" silent during background polling updates', () => {
    const props = $state({
      paused: false,
      intervalMs: 15_000,
      refreshing: false,
      lastUpdatedAt: Date.UTC(2026, 0, 1, 12, 0, 0),
      onRefresh: vi.fn()
    });
    const { target } = mountWithState(LiveRefreshControl, props);

    const visualStatus = target.querySelector('.inline-status')!;
    const liveRegion = target.querySelector('[role="status"]')!;
    const initialVisual = visualStatus.textContent;

    props.refreshing = true;
    flushSync();
    expect(visualStatus.textContent).toContain('Checking now…');
    expect(liveRegion.textContent).toBe('');

    props.refreshing = false;
    props.lastUpdatedAt = Date.UTC(2026, 0, 1, 12, 0, 15);
    flushSync();
    expect(visualStatus.textContent).not.toBe(initialVisual);
    expect(visualStatus.textContent).not.toContain('Checking now…');
    expect(liveRegion.textContent).toBe('');
  });
});
