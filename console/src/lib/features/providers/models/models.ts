import { requestNative } from '#lib/management/transport.js';
import type { components, operations } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { type CursorPage, pageResult, serializeIfMatch, unwrapPage, unwrap, ifMatch } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE, PROVIDER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';
import type { Provider, ProviderModelInventory } from '#lib/domain/providers/api.js';

type Schemas = components['schemas'];

export type ProviderModel = Schemas['ProviderModelResponse'];

export type ProviderModelPage = CursorPage<ProviderModel> & { provider: Provider };

export type ProviderPreset = Schemas['ProviderPresetResponse'];

export async function listProviderModelPage(
  providerId: string,
  cursor?: string,
  signal?: AbortSignal,
  limit = PROVIDER_PAGE_SIZE
): Promise<ProviderModelPage> {
  const page = await requestNative(
    apiClient,
    'get',
    '/api/v1/providers/{provider_id}/models',
    { params: { path: { provider_id: providerId }, query: { limit, cursor } }, signal },
    [['provider', 'configuration']]
  );
  return { ...pageResult(page), provider: page.provider };
}

export async function listProviderModelSnapshot(
  providerId: string,
  signal?: AbortSignal
): Promise<{ items: ProviderModel[]; provider: Provider }> {
  let snapshot: Provider | undefined;
  const items = await collectCursorPages(async (cursor) => {
    const page = await listProviderModelPage(providerId, cursor, signal, COLLECTION_PAGE_SIZE);
    if (snapshot && serializeIfMatch(snapshot.etag) !== serializeIfMatch(page.provider.etag)) {
      throw new Error('The connection changed while models were loaded. Refresh before reviewing them.');
    }
    snapshot ??= page.provider;
    return page;
  });
  if (!snapshot) throw new Error('The model inventory has no connection version.');
  return { items, provider: snapshot };
}

export async function listProviderModelInventoryPage(
  cursor?: string,
  enabled?: boolean,
  signal?: AbortSignal,
  search?: string,
  surface?: components['schemas']['Surface']
): Promise<CursorPage<ProviderModelInventory>> {
  return getProviderModelInventory({ limit: PROVIDER_PAGE_SIZE, cursor, enabled, search, surface }, signal);
}

async function getProviderModelInventory(
  query: operations['list_provider_model_inventory']['parameters']['query'],
  signal?: AbortSignal
): Promise<CursorPage<ProviderModelInventory>> {
  return unwrapPage(await apiClient.GET('/api/v1/provider-models', { params: { query }, signal }));
}

export async function discoverProviderModels(provider: Provider): Promise<Provider> {
  return requestNative(
    apiClient,
    'post',
    '/api/v1/providers/{provider_id}/discovery',
    { params: { path: { provider_id: provider.id }, header: ifMatch(provider.etag) }, body: { models: [] } },
    [['configuration']]
  );
}

export async function declareProviderModels(provider: Provider, modelNames: string[]): Promise<Provider> {
  return requestNative(
    apiClient,
    'post',
    '/api/v1/providers/{provider_id}/discovery',
    {
      params: { path: { provider_id: provider.id }, header: ifMatch(provider.etag) },
      body: {
        models: modelNames.map(
          (model) => ({ upstream_model: model, display_name: model }) satisfies Schemas['DiscoveredModelRequest']
        )
      }
    },
    [['configuration']]
  );
}

export type Capability = Schemas['CapabilityInput'];

export async function modelCapabilityOptions(kind: Schemas['ProviderKind']) {
  return unwrap(
    await apiClient.GET('/api/v1/provider-kinds/{provider_kind}/capabilities', {
      params: { path: { provider_kind: kind } }
    })
  ).capabilities;
}

export async function setProviderModel(
  provider: Provider,
  modelId: string,
  enabled: boolean,
  capabilities?: Capability[]
): Promise<Provider> {
  return requestNative(
    apiClient,
    'patch',
    '/api/v1/providers/{provider_id}/models/{model_id}',
    {
      params: { path: { provider_id: provider.id, model_id: modelId }, header: ifMatch(provider.etag) },
      body: { enabled, capabilities }
    },
    [['configuration']]
  );
}
