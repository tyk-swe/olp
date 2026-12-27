import { createQuery, type CreateQueryOptions } from '@tanstack/svelte-query';
import { apiKeyQueries } from '#lib/domain/api-keys/api.js';
import { projectQueries } from '#lib/domain/projects/api.js';
import { providerQueries } from '#lib/domain/providers/api.js';
import { userQueries, type User } from '#lib/domain/users/api.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { useRole } from '#lib/session/useRole.svelte.js';

export type NamedEntity = { readonly id: string; readonly name: string };

export interface EntityLookup {
  name(id: string | null | undefined): string | undefined;
  readonly isPending: boolean;
  readonly isEnabled: boolean;
  readonly isError: boolean;
}

function indexNames<T extends NamedEntity>(items: readonly T[] | undefined): Readonly<Record<string, string>> {
  const index: Record<string, string> = {};
  for (const item of items ?? []) {
    index[item.id] = item.name;
  }
  return index;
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
  const access = useRole();
  const result = createQuery(() => ({
    ...query(),
    enabled: access.allows(route) && (enabled?.() ?? true),
    select: (items: T[] | undefined) => indexNames(items)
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

export function userLookup(enabled?: () => boolean): EntityLookup {
  const access = useRole();
  const result = createQuery(() => ({
    ...userQueries.all(),
    enabled: access.allows('GET /api/v1/users') && (enabled?.() ?? true),
    notifyOnChangeProps: 'all',
    select: (items: User[] | undefined) => {
      const index: Record<string, string> = {};
      for (const user of items ?? []) {
        const label = user.display_name?.trim() || user.email?.trim();
        if (label) index[user.id] = label;
      }
      return index;
    }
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
