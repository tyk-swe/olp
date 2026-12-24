import type { Query, QueryClient } from '@tanstack/svelte-query';
import { providerKeys } from '#lib/domain/providers/api.js';
import { routeKeys } from '#lib/domain/routes/api.js';
import { pricingKeys } from '#lib/features/usage/pricing/pricing.js';

const STATIC_QUERY_KEYS: readonly (readonly unknown[])[] = [
  providerKeys.kinds(),
  providerKeys.vendors(),
  providerKeys.configurationSchemas(),
  routeKeys.dialects(),
  pricingKeys.referenceCatalog()
];

function matchesPrefix(queryKey: readonly unknown[], prefix: readonly unknown[]): boolean {
  if (queryKey.length < prefix.length) return false;
  return prefix.every((segment, index) => queryKey[index] === segment);
}

function hasInfiniteStaleTime(query: Query): boolean {
  const options = query.options as { staleTime?: unknown };
  if (options.staleTime === Infinity) return true;
  return query.observers.some((observer) => observer.options.staleTime === Infinity);
}

export function isStaticMetadataQuery(query: Query): boolean {
  return STATIC_QUERY_KEYS.some((prefix) => matchesPrefix(query.queryKey, prefix)) || hasInfiniteStaleTime(query);
}

export async function invalidatePostApplyQueries(queryClient: QueryClient): Promise<void> {
  await queryClient.invalidateQueries({ predicate: (query) => !isStaticMetadataQuery(query) });
}
