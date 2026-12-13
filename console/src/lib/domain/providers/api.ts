import type { components } from '#lib/management/schema.js';
import { requestNative } from '#lib/management/transport.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { PROVIDER_CREDENTIAL_PAGE_SIZE, PROVIDER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll, collectCursorPages } from '#lib/management/pagination.js';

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
export const listProviderModelInventory = (
  enabled?: boolean,
  signal?: AbortSignal
): Promise<ProviderModelInventory[]> =>
  collectAll((query) => apiClient.GET('/api/v1/provider-models', { params: { query: { ...query, enabled } }, signal }));

const root = ['providers'] as const;
const summaries = [...root, 'summary'] as const;
const modelCatalog = [...root, 'models', 'catalog'] as const;
const page = (cursor?: string) => [...summaries, 'page', cursor ?? 'first'] as const;
const modelInventory = (cursor?: string) => [...modelCatalog, 'inventory', cursor ?? 'first'] as const;
const revisionsOf = (id: string) => [...root, 'revisions', id] as const;
const revision = (id: string, revisionId: string) => [...revisionsOf(id), 'detail', revisionId] as const;
const modelsOf = (id: string) => [...root, 'models', 'of', id] as const;

export const providerKeys = {
  summaries,
  all: () => [...summaries, 'all'] as const,
  filteredPage: (cursor: string | undefined, applied: string) => [...page(cursor), applied] as const,
  detail: (id: string) => [...root, 'detail', id] as const,
  kinds: () => [...root, 'kinds'] as const,
  profiles: () => ['provider-profiles'] as const,
  capabilityOptions: (kind: string) => [...root, 'capability-options', kind] as const,
  credentials: (id: string) => [...root, 'credentials', id] as const,
  revisionsOf,
  revisions: (id: string, cursor?: string) => [...revisionsOf(id), 'page', cursor ?? 'first'] as const,
  revision,
  revisionModels: (id: string, revisionId: string, cursor?: string) =>
    [...revision(id, revisionId), 'models', cursor ?? 'first'] as const,
  modelCatalog,
  filteredModelInventory: (cursor: string | undefined, search: string, surface: string, eligibility: string) =>
    [...modelInventory(cursor), search, surface, eligibility] as const,
  enabledModels: () => [...modelCatalog, 'enabled'] as const,
  modelsOf,
  models: (id: string, cursor?: string) => [...modelsOf(id), cursor ?? 'first'] as const,
  vendors: () => ['provider-vendors'] as const,
  catalogSuggestions: (id: string, etag: string) => [...root, 'catalog-suggestions', id, etag] as const,
  configurationSchemas: () => ['provider-configuration-schemas'] as const,
  slots: (id: string, etag: string) => ['provider-slots', id, etag] as const,
  bulkModels: (id: string, etag: string) => ['bulk-provider-models', id, etag] as const,
  networkCredentials: (id: string) => [...root, 'network-credentials', id] as const,
  billingImport: (id: string) => [...root, 'billing-import', id] as const
};
