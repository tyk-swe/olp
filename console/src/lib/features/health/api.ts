import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { pageResult, unwrap, unwrapPage } from '#lib/management/http.js';
import {
  GATEWAY_EPOCH_PAGE_SIZE,
  PROVIDER_HEALTH_PAGE_SIZE,
  RUNTIME_GENERATION_PAGE_SIZE
} from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';
import { type CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type RequestMetadataGatewayEpoch = components['schemas']['RequestMetadataGatewayEpochResponse'];
export type RequestMetadataEpochAcknowledgement = components['schemas']['RequestMetadataEpochAcknowledgementResponse'];
export type ProviderHealth = components['schemas']['ProviderHealthItem'];
export type Readiness = components['schemas']['HealthResponse'];
export type RuntimeGeneration = components['schemas']['RuntimeGenerationItem'];

export type RequestMetadataGatewayEpochState = 'open' | 'gracefully_closed' | 'unresolved' | 'acknowledged';

export async function listRequestMetadataGatewayEpochs(
  state: RequestMetadataGatewayEpochState,
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<RequestMetadataGatewayEpoch>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/request-metadata/gateway-epochs', {
      params: { query: { state, cursor, limit: GATEWAY_EPOCH_PAGE_SIZE } },
      signal
    })
  );
}

export async function acknowledgeRequestMetadataGatewayEpoch(
  processEpoch: string
): Promise<RequestMetadataEpochAcknowledgement> {
  return unwrap(
    await apiClient.POST('/api/v1/request-metadata/gateway-epochs/{process_epoch}/acknowledge', {
      params: { path: { process_epoch: processEpoch } }
    })
  );
}

export async function getReadiness(signal?: AbortSignal): Promise<Readiness> {
  return unwrap(await apiClient.GET('/api/v1/health/ready', { signal }));
}

export async function listProviderHealth(
  windowMinutes = 15,
  signal?: AbortSignal
): Promise<{ window_minutes: number; items: ProviderHealth[] }> {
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

export async function listRuntimeGenerations(
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<RuntimeGeneration>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/runtime-generations', {
      params: { query: compactQuery({ cursor, limit: RUNTIME_GENERATION_PAGE_SIZE }) },
      signal
    })
  );
}

export const healthKeys = {
  readiness: () => ['health', 'readiness'] as const,
  providers: (windowMinutes: number) => ['health', 'providers', windowMinutes] as const,
  persistence: () => ['health', 'persistence'] as const,
  generations: (cursor?: string) => ['health', 'generations', cursor ?? 'first'] as const,
  epochs: (cursor?: string) => ['health', 'epochs', cursor ?? 'first'] as const
};
