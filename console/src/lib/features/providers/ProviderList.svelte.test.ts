import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import ProviderList from './ProviderList.svelte';
import { providerList } from './providerPagination.js';
import { provider as providerFixture } from './test/fixtures';

it('renders native table semantics and contextual action links for providers', async () => {
  serve(
    routes({
      'GET /api/v1/providers': {
        items: [
          providerFixture({ id: 'prov-1', name: 'OpenAI Primary' }),
          providerFixture({ id: 'prov-2', name: 'Anthropic Prod' })
        ],
        next_cursor: null
      }
    })
  );

  const listState = $state(providerList.empty());
  const { target } = mountWithState(ProviderList, { listState });

  await eventually(() => {
    expect(target.querySelectorAll('tbody tr')).toHaveLength(2);
  });

  const table = target.querySelector('table');
  expect(table?.querySelector('caption.sr-only')?.textContent).toBe('Configured providers');
  expect([...(table?.querySelectorAll('thead th') ?? [])].every((th) => th.getAttribute('scope') === 'col')).toBe(true);

  const actionLabels = [...target.querySelectorAll('tbody td.manage a')].map((link) => link.getAttribute('aria-label'));
  expect(actionLabels).toEqual(['View OpenAI Primary', 'View Anthropic Prod']);
});

it('shows a permission-gated Import LiteLLM config action in the empty state', async () => {
  serve(routes({ 'GET /api/v1/providers': { items: [], next_cursor: null } }), ['read', 'configure']);
  const permittedState = $state(providerList.empty());
  const permitted = mountWithState(ProviderList, { listState: permittedState });
  await eventually(() =>
    expect(
      permitted.target.querySelector('a[href$="/settings/configuration?format=litellm"]')?.textContent?.trim()
    ).toBe('Import LiteLLM config')
  );
  expect(permitted.target.querySelector('a[href$="/settings/configuration?format=portkey"]')?.textContent?.trim()).toBe(
    'Import Portkey config'
  );
  expect(permitted.target.querySelector('a[href$="/providers/new"]')?.textContent?.trim()).toBe('Add provider');

  serve(routes({ 'GET /api/v1/providers': { items: [], next_cursor: null } }), ['read']);
  const viewerState = $state(providerList.empty());
  const viewer = mountWithState(ProviderList, { listState: viewerState });
  await eventually(() => expect(viewer.target.textContent).toContain('No providers configured'));
  expect(viewer.target.querySelector('a[href*="format=litellm"]')).toBeNull();
  expect(viewer.target.querySelector('a[href*="format=portkey"]')).toBeNull();
});
