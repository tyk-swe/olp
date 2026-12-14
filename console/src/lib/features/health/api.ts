import { keepPreviousData, queryOptions } from '@tanstack/svelte-query';
import { usageCompleteness } from '#lib/features/usage/usage.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { type CursorPage, pageResult, unwrap, unwrapPage } from '#lib/management/http.js';
import {
  GATEWAY_EPOCH_PAGE_SIZE,
  PROVIDER_HEALTH_PAGE_SIZE,
  RUNTIME_GENERATION_PAGE_SIZE
} from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';
import { compactQuery } from '#lib/management/query.js';

export type GatewayEpoch = components['schemas']['RequestMetadataGatewayEpochResponse'];
export type ProviderHealth = components['schemas']['ProviderHealthItem'];
export type Readiness = components['schemas']['HealthResponse'];

const refetchInterval = 15_000;

async function listEpochs(cursor: string | undefined, signal: AbortSignal): Promise<CursorPage<GatewayEpoch>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/request-metadata/gateway-epochs', {
      params: { query: { state: 'unresolved', cursor, limit: GATEWAY_EPOCH_PAGE_SIZE } },
      signal
    })
  );
}

export async function acknowledgeGatewayEpoch(processEpoch: string) {
  return unwrap(
    await apiClient.POST('/api/v1/request-metadata/gateway-epochs/{process_epoch}/acknowledge', {
      params: { path: { process_epoch: processEpoch } }
    })
  );
}

async function listProviderHealth(windowMinutes: number, signal: AbortSignal) {
  let responseWindow = windowMinutes;
  const items = await collectCursorPages(async (cursor) => {
    const response = await apiClient.GET('/api/v1/provider-health', {
      params: { query: { window_minutes: windowMinutes, cursor, limit: PROVIDER_HEALTH_PAGE_SIZE } },
      signal
    });
    const page = unwrap(response);
    responseWindow = page.window_minutes;
    return pageResult(page);
  });
  return { window_minutes: responseWindow, items };
}

async function listGenerations(cursor: string | undefined, signal: AbortSignal) {
  return unwrapPage(
    await apiClient.GET('/api/v1/runtime-generations', {
      params: { query: compactQuery({ cursor, limit: RUNTIME_GENERATION_PAGE_SIZE }) },
      signal
    })
  );
}

export const healthQueries = {
  readiness: () =>
    queryOptions({
      queryKey: ['health', 'readiness'],
      queryFn: async ({ signal }) => unwrap(await apiClient.GET('/api/v1/health/ready', { signal })),
      refetchInterval
    }),
  providers: (windowMinutes: number) =>
    queryOptions({
      queryKey: ['health', 'providers', windowMinutes],
      queryFn: ({ signal }) => listProviderHealth(windowMinutes, signal),
      placeholderData: keepPreviousData,
      refetchInterval
    }),
  persistence: (enabled: boolean) =>
    queryOptions({
      queryKey: ['health', 'persistence'],
      queryFn: ({ signal }) => {
        const end = new Date();
        const start = new Date(end.valueOf() - 24 * 60 * 60 * 1000);
        return usageCompleteness({ start: start.toISOString(), end: end.toISOString() }, signal);
      },
      enabled,
      refetchInterval
    }),
  generations: (cursor: string | undefined, enabled: boolean) =>
    queryOptions({
      queryKey: ['health', 'generations', cursor ?? 'first'],
      queryFn: ({ signal }) => listGenerations(cursor, signal),
      placeholderData: keepPreviousData,
      enabled,
      refetchInterval
    }),
  epochs: (cursor: string | undefined, enabled: boolean) =>
    queryOptions({
      queryKey: ['health', 'epochs', cursor ?? 'first'],
      queryFn: ({ signal }) => listEpochs(cursor, signal),
      placeholderData: keepPreviousData,
      enabled,
      refetchInterval
    })
};
