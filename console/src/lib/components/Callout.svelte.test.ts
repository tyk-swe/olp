import { createRawSnippet } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import Callout from './Callout.svelte';

const text = (body: string) => createRawSnippet(() => ({ render: () => `<p>${body}</p>` }));

describe('Callout', () => {
  it('preserves default tone-based roles when live is omitted', () => {
    const info = mountWithState(Callout, { tone: 'info', children: text('Info') }).target.querySelector('.callout')!;
    expect(info.getAttribute('role')).toBe('note');
    expect(info.getAttribute('aria-live')).toBeNull();

    const warning = mountWithState(Callout, { tone: 'warning', children: text('Warning') }).target.querySelector(
      '.callout'
    )!;
    expect(warning.getAttribute('role')).toBe('note');
    expect(warning.getAttribute('aria-live')).toBeNull();

    const success = mountWithState(Callout, { tone: 'success', children: text('Success') }).target.querySelector(
      '.callout'
    )!;
    expect(success.getAttribute('role')).toBe('status');
    expect(success.getAttribute('aria-live')).toBeNull();

    const danger = mountWithState(Callout, { tone: 'danger', children: text('Danger') }).target.querySelector(
      '.callout'
    )!;
    expect(danger.getAttribute('role')).toBe('alert');
    expect(danger.getAttribute('aria-live')).toBeNull();
  });

  it('renders role="status" and aria-live="polite" when live="polite"', () => {
    const info = mountWithState(Callout, {
      tone: 'info',
      live: 'polite',
      title: 'Summary',
      children: text('Translated')
    }).target.querySelector('.callout')!;
    expect(info.getAttribute('role')).toBe('status');
    expect(info.getAttribute('aria-live')).toBe('polite');

    const warning = mountWithState(Callout, {
      tone: 'warning',
      live: 'polite',
      children: text('Check delivery')
    }).target.querySelector('.callout')!;
    expect(warning.getAttribute('role')).toBe('status');
    expect(warning.getAttribute('aria-live')).toBe('polite');
  });

  it('renders role="alert" without aria-live when live="assertive"', () => {
    const warning = mountWithState(Callout, {
      tone: 'warning',
      live: 'assertive',
      title: 'Refused',
      children: text('Policy refusal')
    }).target.querySelector('.callout')!;
    expect(warning.getAttribute('role')).toBe('alert');
    expect(warning.getAttribute('aria-live')).toBeNull();
  });
});
