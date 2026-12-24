import { QueryClient } from '@tanstack/svelte-query';
import { describe, expect, it } from 'vitest';
import { providerKeys } from '#lib/domain/providers/api.js';
import { routeKeys } from '#lib/domain/routes/api.js';
import { pricingKeys } from '#lib/features/usage/pricing/pricing.js';
import { invalidatePostApplyQueries } from './cacheInvalidation.js';

describe('invalidatePostApplyQueries', () => {
  it('invalidates mutable resource queries while preserving immutable static metadata queries', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 30_000 } } });

    // Seed mutable queries
    client.setQueryData(providerKeys.all(), [{ id: 'p-1' }]);
    client.setQueryData(routeKeys.all(), [{ id: 'r-1' }]);
    client.setQueryData(pricingKeys.sources(), [{ id: 's-1' }]);

    // Seed immutable static catalog queries
    client.setQueryData(providerKeys.kinds(), [{ kind: 'openai' }]);
    client.setQueryData(providerKeys.vendors(), [{ id: 'openai' }]);
    client.setQueryData(providerKeys.configurationSchemas(), { ProviderNetworkOptions: {} });
    client.setQueryData(routeKeys.dialects(), [{ id: 'openai' }]);
    client.setQueryData(pricingKeys.referenceCatalog(), { model_count: 100 });

    // Seed an arbitrary query fetched with staleTime: Infinity
    await client.fetchQuery({
      queryKey: ['custom-static-metadata'],
      queryFn: () => Promise.resolve({ version: 1 }),
      staleTime: Infinity
    });

    await invalidatePostApplyQueries(client);

    expect(client.getQueryState(providerKeys.all())?.isInvalidated).toBe(true);
    expect(client.getQueryState(routeKeys.all())?.isInvalidated).toBe(true);
    expect(client.getQueryState(pricingKeys.sources())?.isInvalidated).toBe(true);

    expect(client.getQueryState(providerKeys.kinds())?.isInvalidated).toBe(false);
    expect(client.getQueryState(providerKeys.vendors())?.isInvalidated).toBe(false);
    expect(client.getQueryState(providerKeys.configurationSchemas())?.isInvalidated).toBe(false);
    expect(client.getQueryState(routeKeys.dialects())?.isInvalidated).toBe(false);
    expect(client.getQueryState(pricingKeys.referenceCatalog())?.isInvalidated).toBe(false);
    expect(client.getQueryState(['custom-static-metadata'])?.isInvalidated).toBe(false);
  });
});
