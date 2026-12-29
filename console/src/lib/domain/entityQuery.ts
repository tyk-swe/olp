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

type EntityQueryState = {
  readonly isError: boolean;
  readonly error: unknown;
  readonly isEnabled: boolean;
  readonly isPending: boolean;
  readonly isFetching: boolean;
  readonly refetch: () => Promise<unknown>;
};

type EntityPaginationAdapter = {
  readonly hasNextPage?: () => boolean;
  readonly isFetchingNextPage?: () => boolean;
  readonly fetchNextPage?: () => Promise<unknown>;
  readonly serverFiltered?: boolean;
};

function isEntityQueryEnabled(
  allows: (route: ManagementRoute) => boolean,
  route: ManagementRoute,
  params?: EntitySourceParams
): boolean {
  return allows(route) && (params?.enabled ? params.enabled() : true);
}

function toEntitySourceResult(
  result: EntityQueryState,
  allows: (route: ManagementRoute) => boolean,
  route: ManagementRoute,
  getData: () => EntityOption[] | undefined,
  pagination?: EntityPaginationAdapter
): EntitySourceResult {
  const source: EntitySourceResult = {
    get data() {
      return getData();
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
    get hasNextPage() {
      return pagination?.hasNextPage ? pagination.hasNextPage() : false;
    },
    get isFetchingNextPage() {
      return pagination?.isFetchingNextPage ? pagination.isFetchingNextPage() : false;
    },
    serverFiltered: pagination?.serverFiltered ?? false,
    refetch: () => result.refetch()
  };

  if (pagination?.fetchNextPage) {
    return Object.defineProperty(source, 'fetchNextPage', {
      value: pagination.fetchNextPage,
      enumerable: true,
      configurable: true
    });
  }

  return source;
}

export function entityOptions<T, K extends readonly unknown[]>(
  query: () => CreateQueryOptions<T[], Error, T[], K>,
  route: ManagementRoute,
  format: (item: T) => EntityOption,
  params?: EntitySourceParams
): EntitySourceResult {
  const { allows } = useRole();
  const result = createQuery(() => ({
    ...query(),
    enabled: isEntityQueryEnabled(allows, route, params),
    select: (items: T[]) => items.map(format)
  }));
  return toEntitySourceResult(result, allows, route, () => result.data);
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
      enabled: isEntityQueryEnabled(allows, route, params),
      placeholderData: serverFiltered ? keepPreviousData : undefined
    };
  });
  return toEntitySourceResult(
    result,
    allows,
    route,
    () => {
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
    {
      hasNextPage: () => result.hasNextPage,
      isFetchingNextPage: () => result.isFetchingNextPage,
      fetchNextPage: () => result.fetchNextPage(),
      serverFiltered
    }
  );
}
