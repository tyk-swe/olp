import { createQuery, queryOptions } from '@tanstack/svelte-query';
import { authenticationCapabilities, sessionKeys } from './api';

export const serviceCapabilitiesQuery = queryOptions({
  queryKey: sessionKeys.serviceCapabilities,
  queryFn: ({ signal }) => authenticationCapabilities(signal),
  staleTime: 5 * 60_000
});

export function useServiceCapabilities() {
  const capabilities = createQuery(() => serviceCapabilitiesQuery);
  return {
    get localLoginEnabled() {
      return capabilities.data?.local_login_enabled === true;
    },
    get managementNetworkRestricted() {
      return capabilities.data?.management_network_restricted === true;
    },
    get limitsEnforced() {
      return capabilities.data !== undefined && capabilities.data.limits_enforced !== false;
    },
    get agentsActive() {
      return capabilities.data?.agents_active === true;
    },
    get codeModeActive() {
      return capabilities.data?.code_mode_active === true;
    },
    get pending() {
      return capabilities.isPending;
    },
    get error() {
      return capabilities.data === undefined ? capabilities.error : null;
    },
    retry() {
      return capabilities.refetch();
    }
  };
}
