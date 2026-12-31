import { queryOptions } from '@tanstack/svelte-query';
import { requestNative } from '#lib/management/transport.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { type CursorPage, pageResult, serializeIfMatch, unwrap, ifMatch } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE, PROVIDER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';
import { providerKeys, type Provider } from '#lib/domain/providers/api.js';

type Schemas = components['schemas'];

export type ProviderModel = Schemas['ProviderModelResponse'];

export type ProviderModelPage = CursorPage<ProviderModel> & { provider: Provider };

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

export async function modelCapabilityOptions(kind: Schemas['ProviderKind'], signal?: AbortSignal) {
  return unwrap(
    await apiClient.GET('/api/v1/provider-kinds/{provider_kind}/capabilities', {
      params: { path: { provider_kind: kind } },
      signal
    })
  ).capabilities;
}

export const providerModelQueries = {
  snapshot: (providerId: string) =>
    queryOptions({
      queryKey: providerKeys.snapshot(providerId),
      queryFn: ({ signal }) => listProviderModelSnapshot(providerId, signal)
    }),
  capabilityOptions: (kind: Schemas['ProviderKind']) =>
    queryOptions({
      queryKey: providerKeys.kindCapabilities(kind),
      staleTime: Infinity,
      gcTime: Infinity,
      queryFn: ({ signal }) => modelCapabilityOptions(kind, signal)
    })
};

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

export const MAX_BATCH_MODELS = 64;

export async function setProviderModels(provider: Provider, modelIds: string[], enabled: boolean): Promise<Provider> {
  return requestNative(
    apiClient,
    'patch',
    '/api/v1/providers/{provider_id}/models',
    {
      params: { path: { provider_id: provider.id }, header: ifMatch(provider.etag) },
      body: { model_ids: modelIds, enabled }
    },
    [['configuration']]
  );
}
