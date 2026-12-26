import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import TruncatedValue from './TruncatedValue.svelte';

afterEach(() => {
  vi.useRealTimers();
});

describe('TruncatedValue', () => {
  it('renders shortened text, reveals the full value on activation, copies it, and dismisses on Escape', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal('navigator', { clipboard: { writeText } });

    const digest = 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';
    const { target } = mountWithState(
      TruncatedValue,
      { value: digest, display: 'sha256:01234567…', label: 'SHA-256 digest', mono: true },
      { attach: true }
    );

    const trigger = target.querySelector<HTMLButtonElement>('button[type="button"]')!;
    expect(trigger.textContent?.trim()).toBe('sha256:01234567…');
    expect(trigger.getAttribute('aria-expanded')).toBe('false');

    const panel = target.querySelector<HTMLDivElement>(`#${trigger.getAttribute('aria-controls')}`)!;
    expect(panel.textContent?.trim()).toBe('');

    trigger.focus();
    flushSync(() => trigger.click());

    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(panel.textContent).toContain(digest);

    const copyBtn = panel.querySelector<HTMLButtonElement>('button[type="button"]')!;
    expect(copyBtn.textContent).toContain('Copy');
    copyBtn.focus();
    copyBtn.click();

    await eventually(() => expect(writeText).toHaveBeenCalledWith(digest));

    // Pressing Escape while focus is inside the popover closes it and returns focus to the trigger.
    flushSync(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    });

    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(trigger);
  });

  it('persists while hovered across trigger and panel and omits CopyButton when copyable is false', () => {
    vi.useFakeTimers();

    const { target } = mountWithState(TruncatedValue, {
      value: 'A full provider description that is clamped to two lines in the summary card.',
      label: 'Provider description',
      clampLines: 2,
      copyable: false
    });

    const trigger = target.querySelector<HTMLButtonElement>('button[type="button"]')!;
    const panel = target.querySelector<HTMLDivElement>(`#${trigger.getAttribute('aria-controls')}`)!;

    flushSync(() => trigger.dispatchEvent(new MouseEvent('mouseenter')));
    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(panel.textContent).toContain('A full provider description');
    expect(panel.querySelector('button')).toBeNull();

    flushSync(() => trigger.dispatchEvent(new MouseEvent('mouseleave')));
    flushSync(() => panel.dispatchEvent(new MouseEvent('mouseenter')));
    vi.advanceTimersByTime(300);
    expect(trigger.getAttribute('aria-expanded')).toBe('true');
  });
});
