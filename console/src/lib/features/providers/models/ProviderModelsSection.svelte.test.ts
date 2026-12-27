import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';
import { provider as providerFixture, providerKind, providerModel } from '../test/fixtures.js';
import ProviderDetail from '../ProviderDetail.svelte';

const providerId = '11111111-1111-1111-1111-111111111111';
const providerUrl = new SvelteURL(`http://localhost/providers/${providerId}?view=models`);

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return providerUrl;
    }
  }
}));

const cap = [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'certified' as const }];

function inventoryItem(overrides: {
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
    provider_id: providerId,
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

describe('ProviderModelsSection', () => {
  it('renders the shared inventory without the Provider column, supports bulk enable, manual declaration, and links to /models?provider=', async () => {
    const provider = providerFixture({
      id: providerId,
      name: 'OpenAI Production',
      state: 'active',
      pending_activation: false,
      etag: 'etag-1'
    });
    const items = [
      inventoryItem({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: true }),
      inventoryItem({ id: 'm2', upstream: 'gpt-4o-mini', enabled: false, available: true })
    ];
    const batchPatch = vi.fn(async (request: Request) => {
      expect(await request.json()).toEqual({ model_ids: ['m1', 'm2'], enabled: true });
      for (const item of items) item.model.enabled = true;
      return json({ ...provider, etag: 'etag-2' });
    });
    const activate = vi.fn(() => json({ runtime_generation: { sequence: 10 } }));
    const declare = vi.fn(async (request: Request) => {
      expect(await request.json()).toEqual({ models: [{ upstream_model: 'gpt-4.1', display_name: 'gpt-4.1' }] });
      return json({ ...provider, model_count: 3, etag: 'etag-3' });
    });
    const inventoryQueries: Array<string | null> = [];

    serve(
      routes({
        'GET /api/v1/provider-kinds': { items: [providerKind({ label: 'Compatible' })] },
        'GET /api/v1/provider-vendors': [],
        [`GET /api/v1/providers/${providerId}`]: provider,
        [`GET /api/v1/providers/${providerId}/models`]: {
          provider,
          items: items.map((entry) => entry.model),
          next_cursor: null
        },
        'GET /api/v1/provider-models': (request) => {
          inventoryQueries.push(new URL(request.url).searchParams.get('provider_id'));
          return { items, next_cursor: null };
        },
        [`PATCH /api/v1/providers/${providerId}/models`]: batchPatch,
        [`POST /api/v1/providers/${providerId}/activate`]: activate,
        [`POST /api/v1/providers/${providerId}/discovery`]: declare
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ProviderDetail, { providerId }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    expect(inventoryQueries).toContain(providerId);
    expect(target.querySelector('tbody td.provider-col')).toBeNull();
    expect(target.querySelector('thead th.provider-col')).toBeNull();

    const openInModels = target.querySelector<HTMLAnchorElement>(`a[href="/models?provider=${providerId}"]`);
    expect(openInModels?.textContent?.trim()).toBe('Open in Models');

    // Bulk enable selected models
    const selectAll = target.querySelector<HTMLInputElement>('input[data-select-all]')!;
    selectAll.click();
    flushSync();
    await eventually(() => expect(findButton(target, 'Enable selected')?.disabled).toBe(false));
    clickButton(target, 'Enable selected');
    await eventually(() => expect(batchPatch).toHaveBeenCalledTimes(1));
    await eventually(() => expect(activate).toHaveBeenCalledTimes(1));

    // Add models manually
    const details = target.querySelector<HTMLDetailsElement>('details.advanced')!;
    details.open = true;
    details.dispatchEvent(new Event('toggle'));
    flushSync();
    const textarea = await eventually(() => findControl(target, 'Upstream model identifiers', HTMLTextAreaElement));
    setFieldValue(textarea, 'gpt-4.1');
    clickButton(target, 'Add models');
    await eventually(() => expect(declare).toHaveBeenCalledTimes(1));
  });
});
