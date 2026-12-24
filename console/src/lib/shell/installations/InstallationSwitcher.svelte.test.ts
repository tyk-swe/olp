import { flushSync } from 'svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { OVERVIEW } from '#lib/shell/navigationTree.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import InstallationSwitcher from './InstallationSwitcher.svelte';
import { saveInstallations } from './installations';

const staging = { name: 'Staging', origin: 'https://staging.example.test' };
const production = { name: 'Production', origin: 'https://prod.example.test' };

function openMenu(target: ParentNode) {
  const menu = target.querySelector<HTMLDivElement>('[popover]');
  if (!menu) throw new Error('Missing switcher popover');
  const event = new Event('toggle');
  Object.defineProperty(event, 'newState', { value: 'open' });
  menu.dispatchEvent(event);
  flushSync();
  return menu;
}

beforeEach(() => {
  window.localStorage.clear();
});

describe('InstallationSwitcher', () => {
  it('does not navigate when changing the select option and requires explicit form submission', () => {
    saveInstallations(window.localStorage, [staging, production]);
    const navigate = vi.fn<(url: string) => void>();
    const { target } = mountWithState(InstallationSwitcher, { name: 'Local', navigate }, { attach: true });

    openMenu(target);
    const select = findControl(target, 'Installation', HTMLSelectElement);
    const switchButton = findButton(target, 'Switch')!;

    expect(switchButton.disabled).toBe(true);

    setFieldValue(select, staging.origin);

    expect(navigate).not.toHaveBeenCalled();
    expect(switchButton.disabled).toBe(false);

    const switchForm = select.closest('form')!;
    switchForm.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(navigate).toHaveBeenCalledOnce();
    expect(navigate).toHaveBeenCalledWith(`${staging.origin}${OVERVIEW.href}`);
  });

  it('keeps the Switch button disabled when no bookmarks exist or when the current origin is selected', () => {
    const navigate = vi.fn<(url: string) => void>();
    const { target } = mountWithState(InstallationSwitcher, { name: 'Local', navigate }, { attach: true });

    openMenu(target);
    const select = findControl(target, 'Installation', HTMLSelectElement);
    const switchButton = findButton(target, 'Switch')!;

    expect(select.options).toHaveLength(1);
    expect(select.value).toBe(window.location.origin);
    expect(switchButton.disabled).toBe(true);

    select.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(navigate).not.toHaveBeenCalled();
  });

  it('resets the selection to the current origin when the selected bookmark is removed', () => {
    saveInstallations(window.localStorage, [staging]);
    const navigate = vi.fn<(url: string) => void>();
    const { target } = mountWithState(InstallationSwitcher, { name: 'Local', navigate }, { attach: true });

    openMenu(target);
    const select = findControl(target, 'Installation', HTMLSelectElement);
    const switchButton = findButton(target, 'Switch')!;

    setFieldValue(select, staging.origin);
    expect(switchButton.disabled).toBe(false);

    const removeButton = target.querySelector<HTMLButtonElement>('button[aria-label="Remove Staging bookmark"]')!;
    removeButton.click();
    flushSync();

    expect(select.value).toBe(window.location.origin);
    expect(switchButton.disabled).toBe(true);

    select.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(navigate).not.toHaveBeenCalled();
  });
});
