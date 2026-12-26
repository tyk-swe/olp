import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState, setFieldValue } from '#test/mount.js';
import CatalogPage from './CatalogPage.svelte';

function catalogModel(id: string) {
  return {
    id,
    capabilities: {
      operations: ['generation'],
      context_length: 128000,
      max_output_tokens: 4096,
      input_modalities: ['text'],
      output_modalities: ['text'],
      unknown: []
    },
    privacy: { data_collection: false, zero_data_retention: true, regions: ['us'], unknown: [] },
    prices: [],
    samples: []
  };
}

it('announces debounced filter counts and zero-match states in CatalogPage without moving focus', async () => {
  serve(
    routes({
      'GET /api/v1/catalog/public/proj-1': {
        items: [catalogModel('gpt-4o-prod'), catalogModel('claude-sonnet')],
        prices_visible: false
      }
    }),
    ['read']
  );

  const { target } = mountWithState(CatalogPage, { publicProjectId: 'proj-1' }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('gpt-4o-prod'));

  const status = target.querySelector('p.sr-only[role="status"]');
  expect(status).not.toBeNull();
  expect(status?.getAttribute('aria-atomic')).toBe('true');
  expect(status?.textContent).toBe('');

  const searchInput = target.querySelector<HTMLInputElement>('input[type="search"]')!;
  searchInput.focus();
  expect(document.activeElement).toBe(searchInput);

  setFieldValue(searchInput, 'claude');
  await eventually(() => expect(status?.textContent).toBe('1 matching route'));
  expect(document.activeElement).toBe(searchInput);

  setFieldValue(searchInput, 'no-such-route');
  await eventually(() => expect(status?.textContent).toBe('No matching routes'));
  expect(document.activeElement).toBe(searchInput);

  setFieldValue(searchInput, '');
  await eventually(() => expect(status?.textContent).toBe('2 routes'));
  expect(document.activeElement).toBe(searchInput);
});
