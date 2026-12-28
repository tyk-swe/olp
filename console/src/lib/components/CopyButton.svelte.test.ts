import { describe, expect, it, vi } from 'vitest';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import CopyButton from './CopyButton.svelte';

function stubClipboard(writeText: (value: string) => Promise<void>) {
  vi.stubGlobal('navigator', { clipboard: { writeText } });
}

describe('CopyButton', () => {
  it('writes the value and announces that it was copied', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    stubClipboard(writeText);
    const { target } = mountWithState(CopyButton, { value: 'https://gateway.example.test/v1', label: 'Copy URL' });

    findButton(target, 'Copy URL')!.click();

    await eventually(() => expect(target.querySelector('[role=status]')?.textContent?.trim()).toBe('Copied'));
    expect(writeText).toHaveBeenCalledWith('https://gateway.example.test/v1');
  });

  it('offers a manual fallback when the clipboard is refused', async () => {
    stubClipboard(() => Promise.reject(new Error('denied')));
    const { target } = mountWithState(CopyButton, { value: 'secret' });

    findButton(target, 'Copy')!.click();

    await eventually(() =>
      expect(target.querySelector('[role=status]')?.textContent).toContain('Select the text and copy it')
    );
    expect(findButton(target, 'Copy')).toBeDefined();
  });

  it('composes non-icon accessible names with visible text first and updates on copy without stale aria-label', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    stubClipboard(writeText);
    const { target } = mountWithState(CopyButton, { value: 'route-123', label: 'Copy ID', context: 'route route-123' });

    const button = target.querySelector<HTMLButtonElement>('button')!;
    expect(button.getAttribute('aria-label')).toBeNull();
    const srOnly = button.querySelector('.sr-only');
    expect(srOnly?.textContent).toBe(' for route route-123');
    const accessibleName = button.textContent?.replace(/\s+/g, ' ').trim() ?? '';
    const visibleText = accessibleName.replace(srOnly?.textContent ?? '', '').trim();
    expect(visibleText).toBe('Copy ID');
    expect(accessibleName).toBe('Copy ID for route route-123');
    expect(accessibleName.startsWith(visibleText)).toBe(true);

    button.click();

    await eventually(() => expect(button.textContent?.replace(/\s+/g, ' ').trim()).toBe('Copied for route route-123'));
    expect(button.getAttribute('aria-label')).toBeNull();
  });

  it('preserves aria-label on icon-only buttons from ariaLabel or label plus context', () => {
    const explicit = mountWithState(CopyButton, {
      value: 'prov-1',
      label: 'Copy ID',
      ariaLabel: 'Copy provider ID prov-1',
      iconOnly: true
    });
    const explicitButton = explicit.target.querySelector<HTMLButtonElement>('button')!;
    expect(explicitButton.getAttribute('aria-label')).toBe('Copy provider ID prov-1');
    expect(explicitButton.textContent?.trim()).toBe('');

    const contextual = mountWithState(CopyButton, {
      value: 'route-1',
      label: 'Copy ID',
      context: 'route route-1',
      iconOnly: true
    });
    const contextualButton = contextual.target.querySelector<HTMLButtonElement>('button')!;
    expect(contextualButton.getAttribute('aria-label')).toBe('Copy ID for route route-1');
    expect(contextualButton.textContent?.trim()).toBe('');
  });

  it('supports disabled while keeping its persistent status region mounted', () => {
    const writeText = vi.fn(() => Promise.resolve());
    stubClipboard(writeText);
    const { target } = mountWithState(CopyButton, {
      value: 'https://gateway.example.test/usage',
      label: 'Copy link',
      copiedLabel: 'Link copied',
      disabled: true
    });

    const button = findButton(target, 'Copy link')!;
    expect(button.disabled).toBe(true);
    const status = target.querySelector('[role=status]');
    expect(status).not.toBeNull();
    expect(status?.textContent?.trim()).toBe('');

    button.click();
    expect(writeText).not.toHaveBeenCalled();
  });
});
