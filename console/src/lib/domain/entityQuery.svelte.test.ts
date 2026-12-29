import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import type { EntitySourceResult } from '#lib/components/entityOptions.js';
import type { CursorPage } from '#lib/management/http.js';
import type { ManagementOperation, ManagementRoute } from '#lib/management/requirements.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import { entityOptions, namedOptions, paginatedEntityOptions } from './entityQuery.js';

const READ_ROUTE: ManagementRoute = 'GET /api/v1/routes';

const REACTIVE_GETTER_KEYS: readonly (keyof EntitySourceResult)[] = [
  'data',
  'isError',
  'error',
  'isEnabled',
  'isAllowed',
  'isPending',
  'isFetching',
  'hasNextPage',
  'isFetchingNextPage'
];

function setOperations(operations: readonly ManagementOperation[]): void {
  authLifecycle.establishSession({
    user: {
      id: 'owner',
      email: 'owner@example.test',
      display_name: 'Owner',
      role: 'owner',
      access_scope: 'global',
      operations
    },
    csrf_token: 'fixture-csrf'
  });
  flushSync();
}

describe('entityQuery', () => {
  it('preserves reactive getter descriptors and non-paginated defaults for entityOptions', async () => {
    setOperations(['read']);
    const queryFn = vi.fn(async () => [{ id: 'r1', name: 'Primary' }]);

    const { value: source } = mountState(() =>
      entityOptions(
        () => ({ queryKey: ['entityQuery', 'descriptors'], queryFn }),
        READ_ROUTE,
        (item) => ({ value: item.id, label: item.name })
      )
    );

    for (const key of REACTIVE_GETTER_KEYS) {
      const descriptor = Object.getOwnPropertyDescriptor(source, key);
      expect(typeof descriptor?.get, `expected getter for ${key}`).toBe('function');
    }

    expect(source.hasNextPage).toBe(false);
    expect(source.isFetchingNextPage).toBe(false);
    expect(source.serverFiltered).toBe(false);
    expect(source.fetchNextPage).toBeUndefined();
    expect(Object.prototype.hasOwnProperty.call(source, 'fetchNextPage')).toBe(false);

    await eventually(() => {
      expect(source.data).toEqual([{ value: 'r1', label: 'Primary' }]);
      expect(source.isPending).toBe(false);
      expect(source.isFetching).toBe(false);
    });
  });

  it('reacts to useRole permission changes in entityOptions and derived consumers', async () => {
    setOperations(['usage']);
    const queryFn = vi.fn(async () => [{ id: 'r1', name: 'Support' }]);

    const { value } = mountState(() => {
      const source = namedOptions(() => ({ queryKey: ['entityQuery', 'role-reactive'], queryFn }), READ_ROUTE);
      const allowed = $derived(source.isAllowed);
      const items = $derived(source.data ?? []);
      return {
        source,
        get allowed() {
          return allowed;
        },
        get items() {
          return items;
        }
      };
    });

    expect(value.source.isAllowed).toBe(false);
    expect(value.allowed).toBe(false);
    expect(value.source.isEnabled).toBe(false);
    expect(value.items).toEqual([]);
    expect(queryFn).not.toHaveBeenCalled();

    setOperations(['read']);

    await eventually(() => {
      expect(value.source.isAllowed).toBe(true);
      expect(value.allowed).toBe(true);
      expect(value.source.isEnabled).toBe(true);
      expect(value.items).toEqual([{ value: 'r1', label: 'Support' }]);
    });
    expect(queryFn).toHaveBeenCalledTimes(1);
  });

  it('reacts to params.enabled toggles and supports refetch and error state in entityOptions', async () => {
    setOperations(['read']);
    let attempt = 0;
    const queryFn = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) throw new Error('temporary failure');
      return [{ id: 'r2', name: 'Recovered' }];
    });

    const { value } = mountState(() => {
      let enabled = $state(false);
      const source = namedOptions(() => ({ queryKey: ['entityQuery', 'enabled-toggle'], queryFn }), READ_ROUTE, {
        enabled: () => enabled
      });
      return {
        source,
        enable() {
          enabled = true;
          flushSync();
        }
      };
    });

    expect(value.source.isAllowed).toBe(true);
    expect(value.source.isEnabled).toBe(false);
    expect(queryFn).not.toHaveBeenCalled();

    value.enable();

    await eventually(() => {
      expect(value.source.isEnabled).toBe(true);
      expect(value.source.isError).toBe(true);
      expect(value.source.error).toBeInstanceOf(Error);
      expect(value.source.data).toBeUndefined();
    });

    await value.source.refetch();

    await eventually(() => {
      expect(value.source.isError).toBe(false);
      expect(value.source.data).toEqual([{ value: 'r2', label: 'Recovered' }]);
    });
    expect(queryFn).toHaveBeenCalledTimes(2);
  });

  it('preserves reactive getter descriptors, role gating, pagination, filtering, and deduplication in paginatedEntityOptions', async () => {
    setOperations(['usage']);
    const queryFn = vi.fn(
      async ({
        cursor,
        search
      }: {
        cursor?: string;
        search: string;
      }): Promise<CursorPage<{ id: string; name: string }>> => {
        if (!cursor) {
          return {
            items: [
              { id: 'a', name: `Alpha ${search}`.trim() },
              { id: 'skip', name: 'Skipped' },
              { id: 'a', name: 'Duplicate within page' }
            ],
            nextCursor: 'page-2'
          };
        }
        return {
          items: [
            { id: 'a', name: 'Duplicate across pages' },
            { id: 'b', name: `Beta ${search}`.trim() }
          ],
          nextCursor: null
        };
      }
    );

    const { value } = mountState(() => {
      let enabled = $state(true);
      let search = $state('  chat  ');
      const source = paginatedEntityOptions(
        {
          queryKey: (q) => ['entityQuery', 'paginated', q] as const,
          queryFn,
          route: READ_ROUTE,
          format: (item) => ({ value: item.id, label: item.name }),
          filter: (option) => option.value !== 'skip',
          serverFiltered: true
        },
        { enabled: () => enabled, search: () => search }
      );
      return {
        source,
        setEnabled(next: boolean) {
          enabled = next;
          flushSync();
        },
        setSearch(next: string) {
          search = next;
          flushSync();
        }
      };
    });

    for (const key of REACTIVE_GETTER_KEYS) {
      const descriptor = Object.getOwnPropertyDescriptor(value.source, key);
      expect(typeof descriptor?.get, `expected getter for ${key}`).toBe('function');
    }
    expect(typeof value.source.fetchNextPage).toBe('function');
    expect(value.source.serverFiltered).toBe(true);
    expect(value.source.isAllowed).toBe(false);
    expect(value.source.isEnabled).toBe(false);
    expect(queryFn).not.toHaveBeenCalled();

    setOperations(['read']);

    await eventually(() => {
      expect(value.source.isAllowed).toBe(true);
      expect(value.source.isEnabled).toBe(true);
      expect(value.source.hasNextPage).toBe(true);
      expect(value.source.data).toEqual([{ value: 'a', label: 'Alpha chat' }]);
    });

    await value.source.fetchNextPage?.();

    await eventually(() => {
      expect(value.source.hasNextPage).toBe(false);
      expect(value.source.isFetchingNextPage).toBe(false);
      expect(value.source.data).toEqual([
        { value: 'a', label: 'Alpha chat' },
        { value: 'b', label: 'Beta chat' }
      ]);
    });

    value.setEnabled(false);
    expect(value.source.isEnabled).toBe(false);
  });
});
