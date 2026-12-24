import { createRawSnippet } from 'svelte';
import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import CodeBlock from './CodeBlock.svelte';

it('renders a focusable region with the required accessible name and code content', () => {
  const { target } = mountWithState(CodeBlock, {
    label: 'Python SDK example',
    code: 'print("hello")',
    maxHeight: '16rem',
    'data-testid': 'sdk-snippet'
  });

  const pre = target.querySelector('pre')!;
  expect(pre.classList.contains('code-block')).toBe(true);
  expect(pre.getAttribute('role')).toBe('region');
  expect(pre.getAttribute('aria-label')).toBe('Python SDK example');
  expect(pre.getAttribute('tabindex')).toBe('0');
  expect(pre.style.maxHeight).toBe('16rem');
  expect(pre.getAttribute('data-testid')).toBe('sdk-snippet');
  expect(pre.querySelector('code')?.textContent).toBe('print("hello")');
});

it('renders children content and merges extra classes', () => {
  const children = createRawSnippet(() => ({ render: () => '<span>line 1\nline 2</span>' }));
  const { target } = mountWithState(CodeBlock, { label: 'Standard output', class: 'custom-log', children });

  const pre = target.querySelector('pre')!;
  expect(pre.classList.contains('code-block')).toBe(true);
  expect(pre.classList.contains('custom-log')).toBe(true);
  expect(pre.getAttribute('role')).toBe('region');
  expect(pre.getAttribute('aria-label')).toBe('Standard output');
  expect(pre.getAttribute('tabindex')).toBe('0');
  expect(pre.textContent).toBe('line 1\nline 2');
});
