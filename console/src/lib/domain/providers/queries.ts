import { namedOptions } from '#lib/domain/options.js';
import { queryOptions } from '@tanstack/svelte-query';
import {
  listProviderProfiles,
  listProviderModelInventory,
  getProvider,
  listProviderCredentials,
  listProviderKinds,
  listProviderVendors,
  listProviders
} from './api.js';
import { providerKeys } from './api.js';

export const providerQueries = {
  profiles: () =>
    queryOptions({ queryKey: providerKeys.profiles(), queryFn: ({ signal }) => listProviderProfiles(signal) }),
  enabledModels: () =>
    queryOptions({
      queryKey: providerKeys.enabledModels(),
      queryFn: ({ signal }) => listProviderModelInventory(true, signal)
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

export const providerOptions = () => namedOptions(providerQueries.all, 'GET /api/v1/providers');
