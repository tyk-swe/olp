import { createQuery, type CreateQueryOptions } from '@tanstack/svelte-query';
import { named, type EntityOption } from '#lib/components/entityOptions.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { useRole } from '#lib/session/useRole.svelte.js';

export function entityOptions<T, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute,
  format: (item: T) => EntityOption
) {
  const { allows } = useRole();
  return createQuery(() => ({ ...query(), enabled: allows(route), select: (items: T[]) => items.map(format) }));
}

export function namedOptions<T extends { id: string; name: string }, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute
) {
  return entityOptions(query, route, named);
}
