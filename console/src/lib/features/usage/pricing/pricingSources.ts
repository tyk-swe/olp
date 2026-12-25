import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, createHeaders, ifMatch } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';

type Schemas = components['schemas'];

export type PricingSource = Schemas['PricingSource'];
export type PricingSourceSnapshot = Schemas['PricingSourceSnapshot'];
export type PricingSourceSnapshotSummary = Schemas['PricingSourceSnapshotSummary'];
export type PricingSourceRefresh = Schemas['PricingSourceRefreshResponse'];
export type PublishPricingSourceInput = Schemas['PublishPricingSourceRequest'];
export type PricingSourceFormat = Schemas['PricingSourceFormat'];
export type ReferenceCatalog = Schemas['ReferenceCatalog'];

export const listPricingSources = (signal?: AbortSignal): Promise<PricingSource[]> =>
  collectAll((query) => apiClient.GET('/api/v1/pricing/sources', { params: { query }, signal }));

export async function createPricingSource(
  input: {
    name: string;
    format?: PricingSourceFormat;
    url?: string | null;
    enabled?: boolean;
    sync_interval_seconds?: number | null;
    auto_publish?: boolean;
  },
  requestId: string
): Promise<PricingSource> {
  return unwrap(
    await apiClient.POST('/api/v1/pricing/sources', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function updatePricingSource(
  source: PricingSource,
  input: {
    name?: string;
    url?: string | null;
    enabled?: boolean;
    sync_interval_seconds?: number | null;
    auto_publish?: boolean;
  }
): Promise<PricingSource> {
  return unwrap(
    await apiClient.PATCH('/api/v1/pricing/sources/{pricing_source_id}', {
      params: { path: { pricing_source_id: source.id }, header: ifMatch(source.etag) },
      body: input
    })
  );
}

export async function refreshPricingSource(source: PricingSource): Promise<PricingSourceRefresh> {
  return unwrap(
    await apiClient.POST('/api/v1/pricing/sources/{pricing_source_id}/refresh', {
      params: { path: { pricing_source_id: source.id } }
    })
  );
}

export const listPricingSourceSnapshots = (
  source: PricingSource,
  signal?: AbortSignal
): Promise<PricingSourceSnapshotSummary[]> =>
  collectAll((query) =>
    apiClient.GET('/api/v1/pricing/sources/{pricing_source_id}/snapshots', {
      params: { path: { pricing_source_id: source.id }, query },
      signal
    })
  );

export async function publishPricingSnapshot(
  snapshot: Pick<PricingSourceSnapshotSummary, 'id'>,
  input: PublishPricingSourceInput,
  requestId: string
): Promise<Schemas['PricingRevisionResponse']> {
  return unwrap(
    await apiClient.POST('/api/v1/pricing/source-snapshots/{pricing_source_snapshot_id}/publish', {
      params: { path: { pricing_source_snapshot_id: snapshot.id }, header: createHeaders(requestId) },
      body: input
    })
  );
}

/** The signed reference catalog this release ships. */
export async function getReferenceCatalog(signal?: AbortSignal): Promise<ReferenceCatalog> {
  return unwrap(await apiClient.GET('/api/v1/reference-catalog', { signal }));
}
