import { flushSync } from 'svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { PaletteEntry } from '#lib/shell/navigation.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';

const navigation = vi.hoisted(() => ({ goto: vi.fn(async () => {}) }));

vi.mock('$app/navigation', () => ({ goto: navigation.goto }));

const { default: CommandPalette } = await import('./CommandPalette.svelte');

const ENTRIES: readonly PaletteEntry[] = [
  { label: 'Add a provider', href: '/providers/new', group: 'Create', icon: 'provider' },
  { label: 'Create a route', href: '/routes/new', group: 'Create', icon: 'route' },
  { label: 'Overview', href: '/', group: 'Go to', icon: 'overview' }
];

beforeEach(() => {
  navigation.goto.mockClear();
  if (!HTMLElement.prototype.scrollIntoView) {
    HTMLElement.prototype.scrollIntoView = () => {};
  }
});

describe('CommandPalette', () => {
  it('associates the combobox input with an sr-only label', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });

    const input = findControl(target, 'Search pages and actions');
    const label = target.querySelector(`label[for="${input.id}"]`);

    expect(input.getAttribute('role')).toBe('combobox');
    expect(input.id).toBeTruthy();
    expect(label).not.toBeNull();
    expect(label?.classList.contains('sr-only')).toBe(true);
  });

  it('toggles aria-expanded, aria-controls, and aria-activedescendant between matching and empty queries', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });
    const input = findControl(target, 'Search pages and actions');
    const listbox = target.querySelector('[role="listbox"]');

    expect(listbox).not.toBeNull();
    expect(input.getAttribute('aria-expanded')).toBe('true');
    expect(input.getAttribute('aria-controls')).toBe(listbox?.id);
    expect(input.getAttribute('aria-activedescendant')).toBe(target.querySelector('[role="option"]')?.id);

    setFieldValue(input, 'no-such-page');

    expect(target.querySelector('[role="listbox"]')).toBeNull();
    expect(input.getAttribute('aria-expanded')).toBe('false');
    expect(input.getAttribute('aria-controls')).toBeNull();
    expect(input.getAttribute('aria-activedescendant')).toBeNull();

    setFieldValue(input, 'overview');

    const restoredListbox = target.querySelector('[role="listbox"]');
    expect(restoredListbox).not.toBeNull();
    expect(input.getAttribute('aria-expanded')).toBe('true');
    expect(input.getAttribute('aria-controls')).toBe(restoredListbox?.id);
    expect(input.getAttribute('aria-activedescendant')).toBe(target.querySelector('[role="option"]')?.id);
  });

  it('keeps only valid ARIA group, presentation, and option elements inside the listbox', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });
    const listbox = target.querySelector('[role="listbox"]');

    expect(listbox).not.toBeNull();
    const directChildren = [...(listbox?.children ?? [])];
    expect(directChildren.length).toBeGreaterThan(0);
    for (const child of directChildren) {
      expect(child.getAttribute('role')).toBe('group');
    }

    const paragraphs = [...(listbox?.querySelectorAll('p') ?? [])];
    expect(paragraphs.length).toBeGreaterThan(0);
    for (const paragraph of paragraphs) {
      expect(paragraph.getAttribute('role')).toBe('presentation');
    }

    expect(listbox?.querySelectorAll('[role="option"]').length).toBe(ENTRIES.length);
  });

  it('announces filtered and empty results through a mounted polite status region outside the listbox', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });
    const input = findControl(target, 'Search pages and actions');
    const status = target.querySelector('[role="status"]');

    expect(status).not.toBeNull();
    expect(status?.closest('[role="listbox"]')).toBeNull();
    expect(status?.getAttribute('aria-live')).toBe('polite');
    expect(status?.classList.contains('sr-only')).toBe(true);
    expect(status?.textContent?.trim()).toBe('3 results');

    setFieldValue(input, 'overview');

    expect(target.querySelector('[role="status"]')).toBe(status);
    expect(status?.classList.contains('sr-only')).toBe(true);
    expect(status?.textContent?.trim()).toBe('1 result');

    setFieldValue(input, 'missing');

    expect(target.querySelector('[role="status"]')).toBe(status);
    expect(status?.closest('[role="listbox"]')).toBeNull();
    expect(status?.classList.contains('sr-only')).toBe(false);
    expect(status?.classList.contains('none')).toBe(true);
    expect(status?.textContent?.trim()).toBe('Nothing matches “missing”');
  });

  it('preserves keyboard navigation and selection on Enter', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose }, { attach: true });
    const input = findControl(target, 'Search pages and actions');
    const options = [...target.querySelectorAll('[role="option"]')];

    expect(options[0]?.classList.contains('active-option')).toBe(true);
    expect(options[1]?.classList.contains('active-option')).toBe(false);

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
    flushSync();

    expect(input.getAttribute('aria-activedescendant')).toBe(options[1]?.id);
    expect(options[1]?.getAttribute('aria-selected')).toBe('true');
    expect(options[0]?.classList.contains('active-option')).toBe(false);
    expect(options[1]?.classList.contains('active-option')).toBe(true);

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigation.goto).toHaveBeenCalledWith('/routes/new');
  });
});
