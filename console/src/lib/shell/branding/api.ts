import { createQuery, queryOptions } from '@tanstack/svelte-query';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';

export type Branding = components['schemas']['InstallationBrandingResponse'];

export const brandingKey = ['branding'] as const;
export const productName = 'OpenLLMProxy';

export async function getBranding(signal?: AbortSignal): Promise<Branding> {
  return unwrap(await apiClient.GET('/api/v1/branding', { signal, cache: 'no-cache' }));
}

export const brandingQuery = queryOptions({
  queryKey: brandingKey,
  queryFn: ({ signal }) => getBranding(signal),
  staleTime: 10 * 60_000,
  gcTime: 30 * 60_000
});

export function useBranding() {
  return createQuery(() => brandingQuery);
}
