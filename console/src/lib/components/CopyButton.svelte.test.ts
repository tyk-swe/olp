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
    const { target } = mountWithState(CopyButton, {
      value: 'https://gateway.example.test/v1',
      label: 'Copy URL'
    });

    findButton(target, 'Copy URL')!.click();

    await eventually(() =>
      expect(target.querySelector('[role=status]')?.textContent?.trim()).toBe(
        'Copied'
      )
    );
    expect(writeText).toHaveBeenCalledWith('https://gateway.example.test/v1');
  });

  it('offers a manual fallback when the clipboard is refused', async () => {
    stubClipboard(() => Promise.reject(new Error('denied')));
    const { target } = mountWithState(CopyButton, { value: 'secret' });

    findButton(target, 'Copy')!.click();

    await eventually(() =>
      expect(target.querySelector('[role=status]')?.textContent).toContain(
        'Select the text and copy it'
      )
    );
    expect(findButton(target, 'Copy')).toBeDefined();
  });
});
