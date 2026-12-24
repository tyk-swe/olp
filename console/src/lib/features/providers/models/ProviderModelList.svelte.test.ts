import { expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import ProviderModelList from './ProviderModelList.svelte';
import type { ProviderModel } from './models';

const items: ProviderModel[] = [
  { id: 'model-1', upstream_model: 'gpt-4o', display_name: 'GPT-4o', enabled: true, capabilities: [] }
];

it('makes the scrollable list focusable with an accessible name in read-only mode', () => {
  const { target } = mountWithState(ProviderModelList, {
    items,
    busy: false,
    canManage: false,
    manualNames: '',
    declare: vi.fn(async () => {})
  });

  const list = target.querySelector('ul')!;
  expect(list.getAttribute('tabindex')).toBe('0');
  expect(list.getAttribute('role')).toBe('region');
  expect(list.getAttribute('aria-label')).toBe('Provider models');
});

it('omits wrapper tabindex when selection checkboxes are present', () => {
  const { target } = mountWithState(ProviderModelList, {
    items,
    busy: false,
    selection: new Set(['model-1']),
    select: vi.fn(),
    manualNames: '',
    declare: vi.fn(async () => {})
  });

  const list = target.querySelector('ul')!;
  expect(list.hasAttribute('tabindex')).toBe(false);
  expect(list.hasAttribute('role')).toBe(false);
  expect(list.hasAttribute('aria-label')).toBe(false);
});

it('omits wrapper tabindex when toggle buttons are present', () => {
  const { target } = mountWithState(ProviderModelList, {
    items,
    busy: false,
    toggle: vi.fn(),
    manualNames: '',
    declare: vi.fn(async () => {})
  });

  const list = target.querySelector('ul')!;
  expect(list.hasAttribute('tabindex')).toBe(false);
  expect(list.hasAttribute('role')).toBe(false);
  expect(list.hasAttribute('aria-label')).toBe(false);
});
