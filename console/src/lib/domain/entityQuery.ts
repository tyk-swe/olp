import { createInfiniteQuery, createQuery, keepPreviousData, type CreateQueryOptions } from '@tanstack/svelte-query';
import {
  named,
  type EntityOption,
  type EntitySourceParams,
  type EntitySourceResult
} from '#lib/components/entityOptions.js';
import type { CursorPage } from '#lib/management/http.js';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { useRole } from '#lib/session/useRole.svelte.js';

export function entityOptions<T, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute,
  format: (item: T) => EntityOption,
  params?: EntitySourceParams
): EntitySourceResult {
  const { allows } = useRole();
  const result = createQuery(() => ({
    ...query(),
    enabled: allows(route) && (params?.enabled ? params.enabled() : true),
    select: (items: T[]) => items.map(format)
  }));
  return {
    get data() {
      return result.data;
    },
    get isError() {
      return result.isError;
    },
    get error() {
      return result.error;
    },
    get isEnabled() {
      return result.isEnabled;
    },
    get isAllowed() {
      return allows(route);
    },
    get isPending() {
      return result.isPending;
    },
    get isFetching() {
      return result.isFetching;
    },
    hasNextPage: false,
    isFetchingNextPage: false,
    serverFiltered: false,
    refetch: () => result.refetch()
  };
}

export function namedOptions<T extends { id: string; name: string }, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute,
  params?: EntitySourceParams
): EntitySourceResult {
  return entityOptions(query, route, named, params);
}

export function paginatedEntityOptions<T>(
  {
    queryKey,
    queryFn,
    route,
    format,
    filter,
    serverFiltered = false
  }: {
    queryKey: (search: string) => readonly unknown[];
    queryFn: (args: { cursor?: string; search: string; signal?: AbortSignal }) => Promise<CursorPage<T>>;
    route: ManagementRoute;
    format: (item: T) => EntityOption;
    filter?: (option: EntityOption) => boolean;
    serverFiltered?: boolean;
  },
  params?: EntitySourceParams
): EntitySourceResult {
  const { allows } = useRole();
  const result = createInfiniteQuery(() => {
    const search = serverFiltered ? (params?.search?.().trim() ?? '') : '';
    return {
      queryKey: queryKey(search),
      queryFn: ({ pageParam, signal }) => queryFn({ cursor: pageParam, search, signal }),
      initialPageParam: undefined as string | undefined,
      getNextPageParam: (lastPage: CursorPage<T>) => lastPage.nextCursor ?? undefined,
      enabled: allows(route) && (params?.enabled ? params.enabled() : true),
      placeholderData: serverFiltered ? keepPreviousData : undefined
    };
  });
  return {
    get data() {
      if (!result.data) return undefined;
      const seen = new Set<string>();
      const options: EntityOption[] = [];
      for (const page of result.data.pages) {
        for (const item of page.items) {
          const formatted = format(item);
          if (filter && !filter(formatted)) continue;
          if (seen.has(formatted.value)) continue;
          seen.add(formatted.value);
          options.push(formatted);
        }
      }
      return options;
    },
    get isError() {
      return result.isError;
    },
    get error() {
      return result.error;
    },
    get isEnabled() {
      return result.isEnabled;
    },
    get isAllowed() {
      return allows(route);
    },
    get isPending() {
      return result.isPending;
    },
    get isFetching() {
      return result.isFetching;
    },
    get isFetchingNextPage() {
      return result.isFetchingNextPage;
    },
    get hasNextPage() {
      return result.hasNextPage;
    },
    fetchNextPage: () => result.fetchNextPage(),
    serverFiltered,
    refetch: () => result.refetch()
  };
}
