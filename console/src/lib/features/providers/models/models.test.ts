import { describe, expect, it } from 'vitest';
import { PROVIDER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { listProviderKinds, listProviderModelInventory } from '#lib/domain/providers/api.js';
import {
  declareProviderModels,
  discoverProviderModels,
  listProviderModelInventoryPage,
  listProviderModelPage,
  setProviderModel
} from './models.js';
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
            surface: 'openai'
          });
          return { items: [item], next_cursor: 'next-page' };
        }
      })
    );
    expect(
      await listProviderModelInventoryPage('previous-page', false, controller.signal, 'fixture', 'openai')
    ).toEqual({ items: [item], nextCursor: 'next-page' });
  });

  it('collects subsequent inventory pages with the same filters and signal', async () => {
    const controller = new AbortController();
    controller.abort();
    const first = { provider_id: provider.id, model };
    const second = { provider_id: provider.id, model: { ...model, id: 'another-model' } };
    serve(
      routes({
        'GET /api/v1/provider-models': (request) => {
          const url = new URL(request.url);
          expect(url.searchParams.get('enabled')).toBe('true');
          expect(url.searchParams.get('limit')).toBe('200');
          expect(request.signal.aborted).toBe(true);
          if (!url.searchParams.has('cursor')) return { items: [first], next_cursor: 'next-page' };
          expect(url.searchParams.get('cursor')).toBe('next-page');
          return { items: [second], next_cursor: null };
        }
      })
    );
    expect(await listProviderModelInventory(true, controller.signal)).toEqual([first, second]);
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
});
