import { expect, it, vi } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import type { components } from '#lib/management/schema.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import CatalogPage from './CatalogPage.svelte';

it('keeps the public catalog on a failed refresh and hides it after unpublication', async () => {
  const catalog: components['schemas']['ModelCatalogResponse'] = {
    prices_visible: false,
    items: [
      {
        id: 'published-route',
        capabilities: {
          operations: ['generation'],
          operation_support: { generation: 'guaranteed' },
          input_modalities: ['text'],
          output_modalities: ['text'],
          context_length: null,
          max_output_tokens: null,
          supported_parameters: null,
          unknown: []
        },
        privacy: {
          data_collection: null,
          zero_data_retention: null,
          regions: [],
          unknown: []
        },
        samples: [
          {
            sdk: 'openai',
            operation: 'generation',
            language: 'python',
            code: 'client.responses.create()'
          }
        ]
      }
    ]
  };
  const response = vi
    .fn(() => json({ title: 'Catalog unpublished', status: 404 }, 404))
    .mockReturnValueOnce(json(catalog))
    .mockReturnValueOnce(
      json({ title: 'Catalog unavailable', status: 500 }, 500)
    );
  serve((request) => {
    route(request, 'GET', '/api/v1/catalog/public/project');
    return response();
  });
  const { target } = mountWithState(
    CatalogPage,
    { publicProjectId: 'project' },
    {
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  const card = () => target.querySelector('article');
  await eventually(() =>
    expect(card()?.textContent).toContain('published-route')
  );
  const sample = target.querySelector('details');
  expect(sample).not.toBeNull();
  if (sample) sample.open = true;

  await eventually(() =>
    expect(findButton(target, 'Refresh catalog')?.disabled).toBe(false)
  );
  clickButton(target, 'Refresh catalog');
  await eventually(() =>
    expect(target.textContent).toContain('Catalog unavailable')
  );
  expect(card()?.textContent).toContain('published-route');
  expect(target.querySelector('details[open] code')?.textContent).toContain(
    'client.responses.create()'
  );

  clickButton(target, 'Retry');
  await eventually(() =>
    expect(target.textContent).toContain('Catalog unpublished')
  );
  expect(card()).toBeNull();
});
