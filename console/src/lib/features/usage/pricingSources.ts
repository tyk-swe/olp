import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import {
  type CursorPage,
  unwrap,
  unwrapPage,
  createHeaders,
  ifMatch
} from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

type Schemas = components['schemas'];

export type PricingSource = Schemas['PricingSource'];
export type PricingSourceSnapshot = Schemas['PricingSourceSnapshot'];
export type PricingSourceRefresh = Schemas['PricingSourceRefreshResponse'];
export type PublishPricingSourceInput = Schemas['PublishPricingSourceRequest'];
export type PricingSourceFormat = Schemas['PricingSourceFormat'];
export type ReferenceCatalog = Schemas['ReferenceCatalog'];

export async function listPricingSources(
  signal?: AbortSignal
): Promise<PricingSource[]> {
  return collectCursorPages((cursor) => listPricingSourcePage(cursor, signal));
}

async function listPricingSourcePage(
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<PricingSource>> {
  const response = await apiClient.GET('/api/v1/pricing/sources', {
    params: { query: { limit: COLLECTION_PAGE_SIZE, cursor } },
    signal
  });
  return unwrapPage(response);
}

export async function createPricingSource(
  input: {
    name: string;
    format?: PricingSourceFormat;
    url?: string | null;
    enabled?: boolean;
  },
  requestId: string
): Promise<PricingSource> {
  const response = await apiClient.POST('/api/v1/pricing/sources', {
    params: { header: createHeaders(requestId) },
    body: input
  });
  return unwrap(response);
}

export async function updatePricingSource(
  source: PricingSource,
  input: { name?: string; url?: string | null; enabled?: boolean }
): Promise<PricingSource> {
  const response = await apiClient.PATCH(
    '/api/v1/pricing/sources/{pricing_source_id}',
    {
      params: {
        path: { pricing_source_id: source.id },
        header: ifMatch(source.etag)
      },
      body: input
    }
  );
  return unwrap(response);
}

export async function refreshPricingSource(
  source: PricingSource
): Promise<PricingSourceRefresh> {
  const response = await apiClient.POST(
    '/api/v1/pricing/sources/{pricing_source_id}/refresh',
    { params: { path: { pricing_source_id: source.id } } }
  );
  return unwrap(response);
}

export async function listPricingSourceSnapshots(
  source: PricingSource,
  signal?: AbortSignal
): Promise<PricingSourceSnapshot[]> {
  return collectCursorPages(async (cursor) => {
    const response = await apiClient.GET(
      '/api/v1/pricing/sources/{pricing_source_id}/snapshots',
      {
        params: {
          path: { pricing_source_id: source.id },
          query: { limit: COLLECTION_PAGE_SIZE, cursor }
        },
        signal
      }
    );
    return unwrapPage(response);
  });
}

export async function publishPricingSnapshot(
  snapshot: Pick<PricingSourceSnapshot, 'id'>,
  input: PublishPricingSourceInput,
  requestId: string
): Promise<Schemas['PricingRevisionResponse']> {
  const response = await apiClient.POST(
    '/api/v1/pricing/source-snapshots/{pricing_source_snapshot_id}/publish',
    {
      params: {
        path: { pricing_source_snapshot_id: snapshot.id },
        header: createHeaders(requestId)
      },
      body: input
    }
  );
  return unwrap(response);
}

/** The signed reference catalog this release ships. */
export async function getReferenceCatalog(
  signal?: AbortSignal
): Promise<ReferenceCatalog> {
  const response = await apiClient.GET('/api/v1/reference-catalog', {
    signal
  });
  return unwrap(response);
}
