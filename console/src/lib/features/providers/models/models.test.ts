import { describe, expect, it, vi } from 'vitest';
import { PROVIDER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { listProviderKinds, listProviderModelInventoryPage } from '#lib/domain/providers/api.js';
import {
  declareProviderModels,
  discoverProviderModels,
  listProviderModelPage,
  setProviderModel,
  setProviderModels
} from './models.js';
import { MutationIntent } from '#lib/editing/mutationIntent.js';
import { applyBatchModelChange } from './providerModelActions.js';
import { provider as providerFixture, providerModel } from '#lib/features/providers/test/fixtures.js';

const provider = providerFixture({
  id: 'provider-fixture',
  name: 'Fixture provider',
  connector_ready: true,
  pending_activation: false
});
const model = providerModel({ id: 'model-fixture', upstream_model: 'fixture-model' });
const providerPath = `/api/v1/providers/${provider.id}`;

describe('provider model API', () => {
  it.each([['one-model'], ['first-model', 'second-model']])(
    'declares identifiers using the discovery request contract, %j',
    async (...names: string[]) => {
      serve(
        routes({
          [`POST ${providerPath}/discovery`]: async (request) => {
            expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
            expect(await request.json()).toEqual({
              models: names.map((name) => ({ upstream_model: name, display_name: name }))
            });
            return provider;
          }
        })
      );
      expect(await declareProviderModels(provider, names)).toEqual(provider);
    }
  );

  it('requests automatic discovery with an empty model list', async () => {
    serve(
      routes({
        [`POST ${providerPath}/discovery`]: async (request) => {
          expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
          expect(await request.json()).toEqual({ models: [] });
          return provider;
        }
      })
    );
    expect(await discoverProviderModels(provider)).toEqual(provider);
  });

  it('passes cancellation to provider kinds', async () => {
    const kinds = [{ kind: provider.configuration.kind, label: provider.name }];
    const controller = new AbortController();
    controller.abort();
    const cancelled = (request: Request) => expect(request.signal.aborted).toBe(true);
    serve(
      routes({
        'GET /api/v1/provider-kinds': (request) => {
          cancelled(request);
          return { items: kinds };
        }
      })
    );
    expect(await listProviderKinds(controller.signal)).toEqual(kinds);
  });

  it('loads model pages with their provider and continuation cursor', async () => {
    const controller = new AbortController();
    controller.abort();
    serve(
      routes({
        [`GET ${providerPath}/models`]: (request) => {
          const url = new URL(request.url);
          expect(request.signal.aborted).toBe(true);
          expect(url.searchParams.get('limit')).toBe(String(PROVIDER_PAGE_SIZE));
          expect(url.searchParams.get('cursor')).toBe('previous-page');
          return { provider, items: [model], next_cursor: 'next-page' };
        }
      })
    );
    expect(await listProviderModelPage(provider.id, 'previous-page', controller.signal)).toEqual({
      provider,
      items: [model],
      nextCursor: 'next-page'
    });
  });

  it('filters model inventory pages and preserves continuation', async () => {
    const controller = new AbortController();
    controller.abort();
    const item = { provider_id: provider.id, model };
    serve(
      routes({
        'GET /api/v1/provider-models': (request) => {
          const url = new URL(request.url);
          expect(request.signal.aborted).toBe(true);
          expect(Object.fromEntries(url.searchParams)).toEqual({
            limit: String(PROVIDER_PAGE_SIZE),
            cursor: 'previous-page',
            enabled: 'false',
            search: 'fixture',
            surface: 'openai',
            provider_id: provider.id
          });
          return { items: [item], next_cursor: 'next-page' };
        }
      })
    );
    expect(
      await listProviderModelInventoryPage('previous-page', false, controller.signal, 'fixture', 'openai', provider.id)
    ).toEqual({ items: [item], nextCursor: 'next-page' });
  });

  it('uses default capabilities when enabling a model', async () => {
    serve(
      routes({
        [`PATCH ${providerPath}/models/${model.id}`]: async (request) => {
          expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
          expect(await request.json()).toEqual({ enabled: true });
          return provider;
        }
      })
    );
    expect(await setProviderModel(provider, model.id, true)).toEqual(provider);
  });

  it('updates multiple models in a single per-provider batch PATCH', async () => {
    serve(
      routes({
        [`PATCH ${providerPath}/models`]: async (request) => {
          expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
          expect(await request.json()).toEqual({ model_ids: ['m1', 'm2'], enabled: true });
          return provider;
        }
      })
    );
    expect(await setProviderModels(provider, ['m1', 'm2'], true)).toEqual(provider);
  });

  it('keeps an earlier batch saved but unpublished when a later PATCH conflicts', async () => {
    const entries = Array.from({ length: 65 }, (_, index) => ({
      provider_id: provider.id,
      provider_name: provider.name,
      model: providerModel({ id: `m${index}` })
    }));
    const active = { ...provider, state: 'active' };
    const activate = vi.fn();
    const patches: { etag: string | null; model_ids: string[] }[] = [];
    serve(
      routes({
        [`GET ${providerPath}`]: active,
        [`PATCH ${providerPath}/models`]: async (request) => {
          const { model_ids } = await request.json();
          patches.push({ etag: request.headers.get('If-Match'), model_ids });
          return patches.length === 1
            ? { ...active, etag: 'second', pending_activation: true }
            : problem(412, 'The provider changed.');
        },
        [`POST ${providerPath}/activate`]: activate
      })
    );

    const result = await applyBatchModelChange(entries, true, new MutationIntent(), () => true);
    const saved = entries.slice(0, 64).map((entry) => entry.model.id);
    expect(patches).toEqual([
      { etag: `"${provider.etag}"`, model_ids: saved },
      { etag: '"second"', model_ids: ['m64'] }
    ]);
    expect(activate).not.toHaveBeenCalled();
    expect(result).toMatchObject({
      updatedModelIds: saved,
      appliedCount: 0,
      pendingActivationCount: 64,
      savedCount: 0,
      error: 'Fixture provider: The provider changed.'
    });
    expect(result?.notice).toContain('Saved eligibility for 64 models.');
  });

  it('groups batch model updates by provider and respects pending_activation', async () => {
    const activeProvider = providerFixture({
      id: 'p-active',
      name: 'OpenAI',
      state: 'active',
      pending_activation: false,
      etag: 'etag-a1'
    });
    const pendingProvider = providerFixture({
      id: 'p-pending',
      name: 'Anthropic',
      state: 'active',
      pending_activation: true,
      etag: 'etag-p1'
    });
    const activateActive = vi.fn(() => json({ runtime_generation: { sequence: 5 } }));
    const activatePending = vi.fn(() => json({ runtime_generation: { sequence: 6 } }));

    serve(
      routes({
        'GET /api/v1/providers/p-active': activeProvider,
        'GET /api/v1/providers/p-pending': pendingProvider,
        'PATCH /api/v1/providers/p-active/models': async (request) => {
          expect(await request.json()).toEqual({ model_ids: ['m1', 'm2'], enabled: true });
          return { ...activeProvider, etag: 'etag-a2' };
        },
        'PATCH /api/v1/providers/p-pending/models': async (request) => {
          expect(await request.json()).toEqual({ model_ids: ['m3'], enabled: true });
          return { ...pendingProvider, etag: 'etag-p2' };
        },
        'POST /api/v1/providers/p-active/activate': activateActive,
        'POST /api/v1/providers/p-pending/activate': activatePending
      })
    );

    const intent = new MutationIntent();

    const result = await applyBatchModelChange(
      [
        { provider_id: 'p-active', provider_name: 'OpenAI', model: providerModel({ id: 'm1' }) },
        { provider_id: 'p-active', provider_name: 'OpenAI', model: providerModel({ id: 'm2' }) },
        { provider_id: 'p-pending', provider_name: 'Anthropic', model: providerModel({ id: 'm3' }) }
      ],
      true,
      intent,
      () => true
    );

    expect(activateActive).toHaveBeenCalledTimes(1);
    expect(activatePending).not.toHaveBeenCalled();
    expect(result).toMatchObject({
      updatedModelIds: ['m1', 'm2', 'm3'],
      appliedCount: 2,
      pendingActivationCount: 1,
      savedCount: 0,
      failures: [],
      error: null
    });
    expect(result?.notice).toContain('Use Save & apply in Settings to publish pending changes.');
  });
});
