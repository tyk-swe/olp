import { createQuery } from '@tanstack/svelte-query';
import { authenticationCapabilities } from './api';
import { sessionKeys } from './sessionKeys';

export function useServiceCapabilities() {
  const capabilities = createQuery(() => ({
    queryKey: sessionKeys.serviceCapabilities,
    queryFn: ({ signal }) => authenticationCapabilities(signal),
    staleTime: 60_000
  }));
  return {
    get localLoginEnabled() {
      return capabilities.data?.local_login_enabled === true;
    },
    get gatewayAvailable() {
      return (
        capabilities.data !== undefined &&
        capabilities.data.gateway_available !== false
      );
    },
    get managementNetworkRestricted() {
      return capabilities.data?.management_network_restricted === true;
    },
    get limitsEnforced() {
      return (
        capabilities.data !== undefined &&
        capabilities.data.limits_enforced !== false
      );
    },
    get notificationsActive() {
      return capabilities.data?.notifications_active === true;
    },
    get payloadCaptureActive() {
      return capabilities.data?.payload_capture_active === true;
    },
    get retentionEnforced() {
      return (
        capabilities.data !== undefined &&
        capabilities.data.retention_enforced !== false
      );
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
