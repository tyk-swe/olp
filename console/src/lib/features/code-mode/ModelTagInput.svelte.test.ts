import { flushSync, tick } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import ModelTagInput from './ModelTagInput.svelte';

describe('ModelTagInput', () => {
  it('moves focus to the next chip remove button when deleting a chip, then to the previous chip, then to the input', async () => {
    const props = $state({ models: ['gpt-4.1', 'claude-sonnet', 'gemini-2.5'] });
    const { target } = mountWithState(ModelTagInput, props, { attach: true });
    const input = target.querySelector<HTMLInputElement>('input[type="text"]')!;

    const firstRemove = target.querySelector<HTMLButtonElement>('button[aria-label="Remove gpt-4.1"]')!;
    firstRemove.focus();
    firstRemove.click();
    await tick();

    expect(props.models).toEqual(['claude-sonnet', 'gemini-2.5']);
    expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove claude-sonnet"]'));

    const lastRemove = target.querySelector<HTMLButtonElement>('button[aria-label="Remove gemini-2.5"]')!;
    lastRemove.focus();
    lastRemove.click();
    await tick();

    expect(props.models).toEqual(['claude-sonnet']);
    expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove claude-sonnet"]'));

    const finalRemove = target.querySelector<HTMLButtonElement>('button[aria-label="Remove claude-sonnet"]')!;
    finalRemove.focus();
    finalRemove.click();
    await tick();

    expect(props.models).toEqual([]);
    expect(document.activeElement).toBe(input);
  });

  it('keeps focus in the text input when deleting the last chip with Backspace', async () => {
    const props = $state({ models: ['gpt-4.1', 'claude-sonnet'] });
    const { target } = mountWithState(ModelTagInput, props, { attach: true });
    const input = target.querySelector<HTMLInputElement>('input[type="text"]')!;

    input.focus();
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Backspace', bubbles: true }));
    flushSync();
    await tick();

    expect(props.models).toEqual(['gpt-4.1']);
    expect(document.activeElement).toBe(input);
  });

  it('moves focus to the next suggestion pill or input when picking suggestions and selecting all', async () => {
    const props = $state({ models: [] as string[], suggestions: ['gpt-4.1', 'claude-sonnet', 'gemini-2.5'] });
    const { target } = mountWithState(ModelTagInput, props, { attach: true });
    const input = target.querySelector<HTMLInputElement>('input[type="text"]')!;

    const firstSuggestion = target.querySelectorAll<HTMLButtonElement>('.suggestion')[0]!;
    firstSuggestion.focus();
    firstSuggestion.click();
    await tick();

    expect(props.models).toEqual(['gpt-4.1']);
    expect(document.activeElement).toBe(target.querySelectorAll<HTMLButtonElement>('.suggestion')[0]);
    expect(document.activeElement?.textContent).toContain('claude-sonnet');

    const selectAll = [...target.querySelectorAll<HTMLButtonElement>('button')].find((btn) =>
      btn.textContent?.includes('Select all')
    )!;
    selectAll.focus();
    selectAll.click();
    await tick();

    expect(props.models).toEqual(['gpt-4.1', 'claude-sonnet', 'gemini-2.5']);
    expect(document.activeElement).toBe(input);
  });
});
