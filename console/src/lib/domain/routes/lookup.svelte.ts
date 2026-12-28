import { createQuery, type CreateQueryResult } from '@tanstack/svelte-query';
import { UUID } from '#lib/listing/filters.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import { lookupRoute, routeKeys, type ActiveRoute } from './api.js';

export function useRouteLookup(
  getRoute: () => string | null | undefined
): CreateQueryResult<ActiveRoute | null, Error> {
  const role = useRole();
  return createQuery(() => {
    const route = getRoute()?.trim() ?? '';
    const canRead = UUID.test(route) ? role.allows('GET /api/v1/routes/{route_id}') : role.allows('GET /api/v1/routes');
    return {
      queryKey: routeKeys.lookup(route),
      queryFn: ({ signal }) => lookupRoute(route, signal),
      enabled: Boolean(route) && canRead
    };
  });
}
