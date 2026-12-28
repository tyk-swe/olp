import { beforeEach, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';
import ProviderDetail from '../ProviderDetail.svelte';
import { provider as providerFixture, providerKind, providerModel } from '../test/fixtures.js';

const providerUrl = new SvelteURL('http://localhost/providers/provider-1?view=models');

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return providerUrl;
    }
  }
}));

const cap = [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'certified' as const }];

function inventoryEntry(overrides: {
  id: string;
  upstream: string;
  enabled: boolean;
  available: boolean;
}): ProviderModelInventory {
  return {
    available: overrides.available,
    lifecycle: null,
    metadata: {
      canonical_model: null,
      context_length: 128000,
      max_output_tokens: 16384,
      input_modalities: ['text'],
      output_modalities: ['text'],
      supported_parameters: null,
      quantization: null,
      region: null,
      deployment: null,
      data_collection: null,
      zero_data_retention: null,
      source: null,
      observed_at: null
    },
    provider_id: 'provider-1',
    provider_kind: 'openai_compatible',
    provider_name: 'OpenAI Production',
    reference_price: {
      currency: 'USD',
      operation: 'generation',
      input_per_million: '2.5',
      output_per_million: '10',
      cached_input_per_million: null
    },
    model: providerModel({
      id: overrides.id,
      upstream_model: overrides.upstream,
      display_name: overrides.upstream,
      enabled: overrides.enabled,
      capabilities: cap
    })
  };
}

beforeEach(() => {
  providerUrl.href = 'http://localhost/providers/provider-1?view=models';
});

it('renders the shared inventory without Provider column, supports bulk actions, manual entry, refresh, and deep link to /models', async () => {
  const provider = providerFixture({
    id: 'provider-1',
    name: 'OpenAI Production',
    state: 'active',
    pending_activation: false,
    etag: 'etag-1'
  });
  const spec = providerKind({ label: 'Compatible' });
  const items: ProviderModelInventory[] = [
    inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: true }),
    inventoryEntry({ id: 'm2', upstream: 'gpt-4o-mini', enabled: true, available: true })
  ];
  const discoverCalls: unknown[] = [];
  const batchPatch = vi.fn(async (request: Request) => {
    expect(await request.json()).toEqual({ model_ids: ['m1'], enabled: true });
    items[0].model.enabled = true;
    return json({ ...provider, etag: 'etag-2' });
  });
  const activate = vi.fn(() => json({ runtime_generation: { sequence: 10 } }));

  serve(
    routes({
      'GET /api/v1/provider-kinds': { items: [spec] },
      'GET /api/v1/provider-vendors': [],
      'GET /api/v1/providers/provider-1': () => provider,
      'GET /api/v1/providers/provider-1/models': () => ({ provider, items: [], next_cursor: null }),
      'GET /api/v1/provider-models': (request) => {
        const url = new URL(request.url);
        expect(url.searchParams.get('provider_id')).toBe('provider-1');
        return { items, next_cursor: null };
      },
      'POST /api/v1/providers/provider-1/discovery': async (request) => {
        discoverCalls.push(await request.json());
        return json({ ...provider, model_count: 2, etag: 'etag-disc' });
      },
      'PATCH /api/v1/providers/provider-1/models': batchPatch,
      'POST /api/v1/providers/provider-1/activate': activate
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(ProviderDetail, { providerId: 'provider-1' }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('gpt-4o'));

  // Provider column is hidden inside single-provider detail view
  expect(target.querySelectorAll('thead th.provider-col')).toHaveLength(0);
  expect(target.querySelectorAll('tbody td.provider-col')).toHaveLength(0);

  // Open in Models deep link
  const openInModels = [...target.querySelectorAll<HTMLAnchorElement>('a')].find((link) =>
    link.textContent?.includes('Open in Models')
  );
  expect(openInModels?.getAttribute('href')).toBe('/models?provider=provider-1');

  // Bulk enable from provider Models tab
  target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4o"]')!.click();
  flushSync();
  await eventually(() => expect(findButton(target, 'Enable selected')?.disabled).toBe(false));
  clickButton(target, 'Enable selected');
  await eventually(() => expect(batchPatch).toHaveBeenCalledTimes(1));
  await eventually(() => expect(activate).toHaveBeenCalledTimes(1));

  // Refresh models
  clickButton(target, 'Refresh models');
  await eventually(() => expect(discoverCalls).toContainEqual({ models: [] }));

  // Add models manually
  const details = [...target.querySelectorAll<HTMLDetailsElement>('details.advanced')].find((el) =>
    el.textContent?.includes('Add models manually')
  )!;
  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  flushSync();
  const textarea = await eventually(() => findControl(target, 'Upstream model identifiers', HTMLTextAreaElement));
  setFieldValue(textarea, 'custom-model-1');
  clickButton(target, 'Add models');
  await eventually(() =>
    expect(discoverCalls).toContainEqual({
      models: [{ upstream_model: 'custom-model-1', display_name: 'custom-model-1' }]
    })
  );
});
