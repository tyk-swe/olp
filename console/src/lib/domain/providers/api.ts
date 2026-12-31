import type { components, operations } from '#lib/management/schema.js';
import { requestNative } from '#lib/management/transport.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { PICKER_PAGE_SIZE, PROVIDER_CREDENTIAL_PAGE_SIZE, PROVIDER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll, collectCursorPages } from '#lib/management/pagination.js';
import { named, type EntitySourceParams } from '#lib/components/entityOptions.js';
import { paginatedEntityOptions } from '#lib/domain/entityQuery.js';
import { queryOptions } from '@tanstack/svelte-query';

type Schemas = components['schemas'];

export type ProviderKind = Schemas['ProviderKind'];
export type ProviderKindCapability = Schemas['ProviderKindCapabilityResponse'];
export type ProviderVendor = Schemas['Vendor'];
export type Provider = Schemas['ProviderDetailResponse'];
export type ProviderSummary = Schemas['ProviderSummaryResponse'];
export type ProviderCredential = Schemas['CredentialResponse'];
export type CredentialSlot = Schemas['CredentialSlot'];
export type CredentialSlotPool = Schemas['SlotList'];

export async function listProviderKinds(signal?: AbortSignal): Promise<ProviderKindCapability[]> {
  const response = await apiClient.GET('/api/v1/provider-kinds', { signal });
  return unwrap(response).items;
}

export async function listProviderVendors(signal?: AbortSignal): Promise<ProviderVendor[]> {
  return unwrap(await apiClient.GET('/api/v1/provider-vendors', { signal }));
}

export const listProviders = (signal?: AbortSignal): Promise<ProviderSummary[]> =>
  collectAll((query) => apiClient.GET('/api/v1/providers', { params: { query }, signal }));

export async function listProviderPage(
  cursor?: string,
  signal?: AbortSignal,
  search?: string,
  limit = PROVIDER_PAGE_SIZE
): Promise<CursorPage<ProviderSummary>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/providers', {
      params: { query: { limit, cursor, search: search || undefined } },
      signal
    })
  );
}

export async function getProvider(id: string, signal?: AbortSignal): Promise<Provider> {
  return requestNative(
    apiClient,
    'get',
    '/api/v1/providers/{provider_id}',
    { params: { path: { provider_id: id } }, signal },
    [['configuration']]
  );
}

export async function listProviderCredentials(id: string, signal?: AbortSignal): Promise<ProviderCredential[]> {
  return collectCursorPages((cursor) => listProviderCredentialPage(id, cursor, signal));
}

async function listProviderCredentialPage(
  id: string,
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<ProviderCredential>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/providers/{provider_id}/credentials', {
      params: { path: { provider_id: id }, query: { cursor, limit: PROVIDER_CREDENTIAL_PAGE_SIZE } },
      signal
    })
  );
}

export async function listCredentialSlots(providerId: string, signal?: AbortSignal): Promise<CredentialSlotPool> {
  return unwrap(
    await apiClient.GET('/api/v1/providers/{provider_id}/credential-slots', {
      params: { path: { provider_id: providerId } },
      signal
    })
  );
}

export type ProviderProfile = Schemas['ProviderProfile'];
export async function listProviderProfiles(signal?: AbortSignal): Promise<ProviderProfile[]> {
  return unwrap(await apiClient.GET('/api/v1/provider-profiles', { signal })).items;
}

export type ProviderModelInventory = Schemas['ProviderModelInventoryResponse'];
export async function listProviderModelInventoryPage(
  cursor?: string,
  enabled?: boolean,
  signal?: AbortSignal,
  search?: string,
  surface?: components['schemas']['Surface'],
  providerId?: string
): Promise<CursorPage<ProviderModelInventory>> {
  return getProviderModelInventory(
    { limit: PROVIDER_PAGE_SIZE, cursor, enabled, search, surface, provider_id: providerId || undefined },
    signal
  );
}

async function getProviderModelInventory(
  query: operations['list_provider_model_inventory']['parameters']['query'],
  signal?: AbortSignal
): Promise<CursorPage<ProviderModelInventory>> {
  return unwrapPage(await apiClient.GET('/api/v1/provider-models', { params: { query }, signal }));
}

const root = ['providers'] as const;
const summaries = [...root, 'summary'] as const;
const modelCatalog = [...root, 'models', 'catalog'] as const;
const page = (cursor?: string) => [...summaries, 'page', cursor ?? 'first'] as const;
const modelInventory = (cursor?: string) => [...modelCatalog, 'inventory', cursor ?? 'first'] as const;
const modelsOf = (id: string) => [...root, 'models', 'of', id] as const;

export const providerKeys = {
  summaries,
  all: () => [...summaries, 'all'] as const,
  filteredPage: (cursor: string | undefined, applied: string) => [...page(cursor), applied] as const,
  detail: (id: string) => [...root, 'detail', id] as const,
  kinds: () => [...root, 'kinds'] as const,
  kindCapabilities: (kind: ProviderKind) => [...root, 'kinds', kind, 'capabilities'] as const,
  profiles: () => ['provider-profiles'] as const,
  credentials: (id: string) => [...root, 'credentials', id] as const,
  modelCatalog,
  filteredModelInventory: (
    cursor: string | undefined,
    search: string,
    surface: string,
    eligibility: string,
    providerId = ''
  ) => [...modelInventory(cursor), search, surface, eligibility, providerId] as const,
  selectedModels: (ids: string) => [...modelCatalog, 'selected', ids] as const,
  modelsOf,
  snapshot: (id: string) => [...modelsOf(id), 'snapshot'] as const,
  models: (id: string, cursor?: string) => [...modelsOf(id), cursor ?? 'first'] as const,
  vendors: () => ['provider-vendors'] as const,
  configurationSchemas: () => ['provider-configuration-schemas'] as const,
  slots: (id: string, etag: string) => ['provider-slots', id, etag] as const,
  networkCredentials: (id: string) => [...root, 'network-credentials', id] as const,
  billingImport: (id: string) => [...root, 'billing-import', id] as const
};

export const providerQueries = {
  profiles: () =>
    queryOptions({ queryKey: providerKeys.profiles(), queryFn: ({ signal }) => listProviderProfiles(signal) }),
  enabledModels: (cursor: string | undefined, search: string) =>
    queryOptions({
      queryKey: providerKeys.filteredModelInventory(cursor, search, 'all', 'enabled'),
      queryFn: ({ signal }) => listProviderModelInventoryPage(cursor, true, signal, search)
    }),
  selectedModels: (ids: string) =>
    queryOptions({
      queryKey: providerKeys.selectedModels(ids),
      enabled: Boolean(ids),
      queryFn: ({ signal }) => getProviderModelInventory({ model_ids: ids, enabled: true, limit: 64 }, signal)
    }),
  all: () => queryOptions({ queryKey: providerKeys.all(), queryFn: ({ signal }) => listProviders(signal) }),
  kinds: () =>
    queryOptions({
      queryKey: providerKeys.kinds(),
      staleTime: Infinity,
      gcTime: Infinity,
      queryFn: ({ signal }) => listProviderKinds(signal)
    }),
  vendors: () =>
    queryOptions({
      queryKey: providerKeys.vendors(),
      staleTime: Infinity,
      gcTime: Infinity,
      queryFn: ({ signal }) => listProviderVendors(signal)
    }),
  credentials: (providerId: string) =>
    queryOptions({
      queryKey: providerKeys.credentials(providerId),
      queryFn: ({ signal }) => listProviderCredentials(providerId, signal)
    }),
  detail: (providerId: string) =>
    queryOptions({
      queryKey: providerKeys.detail(providerId),
      queryFn: ({ signal }) => getProvider(providerId, signal)
    })
};

export const providerOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: (search) => [...summaries, 'picker', search] as const,
      queryFn: ({ cursor, search, signal }) => listProviderPage(cursor, signal, search || undefined, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/providers',
      format: named,
      serverFiltered: true
    },
    params
  );
