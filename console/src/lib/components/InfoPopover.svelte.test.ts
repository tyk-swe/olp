import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import InfoPopover from './InfoPopover.svelte';

afterEach(() => {
  vi.useRealTimers();
});

describe('InfoPopover', () => {
  it('opens on button activation with accessible ARIA attributes and closes on Escape while keeping focus on trigger', () => {
    const { target } = mountWithState(
      InfoPopover,
      { label: 'About capture delivery', text: 'Queued for capture, so delivery is not guaranteed' },
      { attach: true }
    );

    const trigger = target.querySelector<HTMLButtonElement>('button[type="button"]')!;
    const panelId = trigger.getAttribute('aria-controls');
    expect(panelId).toBeTruthy();

    const panel = target.querySelector<HTMLDivElement>(`#${panelId}`)!;
    expect(panel.getAttribute('popover')).toBe('auto');
    expect(panel.getAttribute('role')).toBe('group');
    expect(panel.getAttribute('aria-label')).toBe('About capture delivery');
    expect(trigger.getAttribute('aria-label')).toBe('About capture delivery');
    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    expect(panel.textContent?.trim()).toBe('');

    trigger.focus();
    flushSync(() => trigger.click());

    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(panel.dataset.popoverOpen).toBe('');
    expect(panel.textContent).toContain('Queued for capture, so delivery is not guaranteed');
    expect(document.activeElement).toBe(trigger);

    flushSync(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    });

    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    expect(panel.dataset.popoverOpen).toBeUndefined();
    expect(document.activeElement).toBe(trigger);
  });

  it('stays open when moving the pointer from the trigger onto the panel and closes after leaving both', () => {
    vi.useFakeTimers();

    const { target } = mountWithState(
      InfoPopover,
      { label: 'Orphan span details', text: 'Parent span not found in this trace' },
      { attach: true }
    );

    const trigger = target.querySelector<HTMLButtonElement>('button[type="button"]')!;
    const panel = target.querySelector<HTMLDivElement>(`#${trigger.getAttribute('aria-controls')}`)!;

    flushSync(() => trigger.dispatchEvent(new MouseEvent('mouseenter')));
    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(panel.textContent).toContain('Parent span not found in this trace');

    // Leaving trigger starts a short bridge delay; entering panel cancels it.
    flushSync(() => trigger.dispatchEvent(new MouseEvent('mouseleave')));
    vi.advanceTimersByTime(100);
    flushSync(() => panel.dispatchEvent(new MouseEvent('mouseenter')));
    vi.advanceTimersByTime(300);

    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(panel.dataset.popoverOpen).toBe('');

    // Leaving panel closes after the delay.
    flushSync(() => panel.dispatchEvent(new MouseEvent('mouseleave')));
    flushSync(() => vi.advanceTimersByTime(200));

    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    expect(panel.dataset.popoverOpen).toBeUndefined();
  });

  it('pins open when clicked after hover preview and dismisses on a second click', () => {
    vi.useFakeTimers();

    const { target } = mountWithState(InfoPopover, { label: 'Capture note', text: 'Delivery is not guaranteed' });
    const trigger = target.querySelector<HTMLButtonElement>('button[type="button"]')!;

    flushSync(() => trigger.dispatchEvent(new MouseEvent('mouseenter')));
    expect(trigger.getAttribute('aria-expanded')).toBe('true');

    // Clicking while hover-previewed pins the popover open.
    flushSync(() => trigger.click());
    flushSync(() => trigger.dispatchEvent(new MouseEvent('mouseleave')));
    flushSync(() => vi.advanceTimersByTime(300));
    expect(trigger.getAttribute('aria-expanded')).toBe('true');

    // Second click closes it.
    flushSync(() => trigger.click());
    expect(trigger.getAttribute('aria-expanded')).toBe('false');
  });
});
