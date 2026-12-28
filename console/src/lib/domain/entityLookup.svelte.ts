import { createQuery, type CreateQueryOptions } from '@tanstack/svelte-query';
import { apiKeyQueries } from '#lib/domain/api-keys/api.js';
import { budgetGroupQueries } from '#lib/domain/budget-groups/api.js';
import { organizationQueries } from '#lib/domain/organizations/api.js';
import { projectQueries } from '#lib/domain/projects/api.js';
import { providerQueries } from '#lib/domain/providers/api.js';
import { userQueries } from '#lib/domain/users/api.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { useRole } from '#lib/session/useRole.svelte.js';

export type NamedEntity = { readonly id: string; readonly name: string };

export interface EntityLookup {
  name(id: string | null | undefined): string | undefined;
  readonly isPending: boolean;
  readonly isEnabled: boolean;
  readonly isError: boolean;
}

function indexBy<T extends { readonly id: string }>(
  items: readonly T[] | undefined,
  labelOf: (item: T) => string | null | undefined
): Readonly<Record<string, string>> {
  const index: Record<string, string> = {};
  for (const item of items ?? []) {
    const label = labelOf(item)?.trim();
    if (label) index[item.id] = label;
  }
  return index;
}

function indexNames<T extends NamedEntity>(items: readonly T[] | undefined): Readonly<Record<string, string>> {
  return indexBy(items, (item) => item.name);
}

export function lookupFrom<T extends NamedEntity>(query: {
  readonly data: readonly T[] | undefined;
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly isEnabled?: boolean;
}): EntityLookup {
  const names = $derived(indexNames(query.data));
  return {
    name(id: string | null | undefined) {
      if (!id || !Object.hasOwn(names, id)) return undefined;
      return names[id];
    },
    get isPending() {
      return query.isPending;
    },
    get isEnabled() {
      return query.isEnabled ?? true;
    },
    get isError() {
      return query.isError;
    }
  };
}

export function entityLookup<T extends NamedEntity, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute,
  enabled?: () => boolean
): EntityLookup {
  return keyedLookup(query, route, (item) => item.name, enabled);
}

function keyedLookup<T extends { readonly id: string }, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute,
  labelOf: (item: T) => string | null | undefined,
  enabled?: () => boolean
): EntityLookup {
  const access = useRole();
  const result = createQuery(() => ({
    ...query(),
    enabled: access.allows(route) && (enabled?.() ?? true),
    notifyOnChangeProps: 'all',
    select: (items: T[] | undefined) => indexBy(items, labelOf)
  }));
  return {
    name(id: string | null | undefined) {
      if (!id || !result.data || !Object.hasOwn(result.data, id)) return undefined;
      return result.data[id];
    },
    get isPending() {
      return result.isPending;
    },
    get isEnabled() {
      return result.isEnabled;
    },
    get isError() {
      return result.isError;
    }
  };
}

export const projectLookup = (enabled?: () => boolean) =>
  entityLookup(projectQueries.memberships, 'GET /api/v1/project-memberships', enabled);

export const apiKeyLookup = (enabled?: () => boolean) =>
  entityLookup(apiKeyQueries.all, 'GET /api/v1/api-keys', enabled);

export const providerLookup = (enabled?: () => boolean) =>
  entityLookup(providerQueries.all, 'GET /api/v1/providers', enabled);

export const budgetGroupLookup = (enabled?: () => boolean) =>
  entityLookup(budgetGroupQueries.all, 'GET /api/v1/budget-groups', enabled);

export const organizationLookup = (enabled?: () => boolean) =>
  entityLookup(organizationQueries.all, 'GET /api/v1/organizations', enabled);

export const userLookup = (enabled?: () => boolean) =>
  keyedLookup(userQueries.all, 'GET /api/v1/users', (user) => user.display_name?.trim() || user.email, enabled);
