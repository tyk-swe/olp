import { createRawSnippet, tick } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import FormErrorSummary from './FormErrorSummary.svelte';

const detailsSnippet = createRawSnippet(() => ({
  render: () => '<ul class="field-issues"><li><strong>Name</strong> is required</li></ul>'
}));

describe('FormErrorSummary', () => {
  it('renders nothing when message is empty or undefined', () => {
    const empty = mountWithState(FormErrorSummary, { message: '' });
    expect(empty.target.querySelector('[data-error-summary]')).toBeNull();

    const missing = mountWithState(FormErrorSummary, { message: undefined });
    expect(missing.target.querySelector('[data-error-summary]')).toBeNull();
  });

  it('renders a plain message inside a <p> alert with error summary attributes and optional modifiers', async () => {
    const { target } = mountWithState(
      FormErrorSummary,
      { message: 'Check the highlighted fields.', flush: true, full: true },
      { attach: true }
    );
    await tick();

    const summary = target.querySelector<HTMLElement>('[data-error-summary]');
    expect(summary).not.toBeNull();
    expect(summary!.tagName).toBe('P');
    expect(summary!.classList.contains('inline-problem')).toBe(true);
    expect(summary!.classList.contains('flush')).toBe(true);
    expect(summary!.classList.contains('full')).toBe(true);
    expect(summary!.getAttribute('role')).toBe('alert');
    expect(summary!.getAttribute('tabindex')).toBe('-1');
    expect(summary!.textContent?.trim()).toBe('Check the highlighted fields.');
    expect(document.activeElement).not.toBe(summary);
  });

  it('moves focus to the summary on mount when focus is enabled', async () => {
    const { target } = mountWithState(
      FormErrorSummary,
      { message: 'Could not save policy.', focus: true },
      { attach: true }
    );
    await tick();

    const summary = target.querySelector<HTMLElement>('[data-error-summary]');
    expect(summary).not.toBeNull();
    expect(summary!.tagName).toBe('P');
    expect(document.activeElement).toBe(summary);
  });

  it('renders a <div> container with nested child markup and supports auto-focus when children is provided', async () => {
    const { target } = mountWithState(
      FormErrorSummary,
      { message: 'Validation failed.', focus: true, children: detailsSnippet },
      { attach: true }
    );
    await tick();

    const summary = target.querySelector<HTMLElement>('[data-error-summary]');
    expect(summary).not.toBeNull();
    expect(summary!.tagName).toBe('DIV');
    expect(summary!.classList.contains('inline-problem')).toBe(true);
    expect(summary!.getAttribute('role')).toBe('alert');
    expect(summary!.getAttribute('tabindex')).toBe('-1');
    expect(summary!.textContent).toContain('Validation failed.');
    expect(summary!.querySelector('ul.field-issues li')?.textContent).toContain('Name is required');
    expect(document.activeElement).toBe(summary);
  });
});
