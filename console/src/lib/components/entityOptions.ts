export type EntityOption = { value: string; label: string; detail?: string };

export type EntitySourceParams = { enabled?: () => boolean; search?: () => string };

export type EntitySourceResult = {
  readonly data: EntityOption[] | undefined;
  readonly isError: boolean;
  readonly error: unknown;
  readonly isEnabled: boolean;
  readonly isAllowed?: boolean;
  readonly isPending: boolean;
  readonly isFetching?: boolean;
  readonly isFetchingNextPage?: boolean;
  readonly hasNextPage?: boolean;
  readonly fetchNextPage?: () => Promise<unknown>;
  readonly serverFiltered?: boolean;
  readonly refetch: () => Promise<unknown>;
};

export type EntitySource = (params?: EntitySourceParams) => EntitySourceResult;

export const named = (entity: { id: string; name: string }): EntityOption => ({ value: entity.id, label: entity.name });

export function staticOptions(read: () => EntityOption[]): EntitySource {
  return () => ({
    get data() {
      return read();
    },
    isError: false,
    error: null,
    isEnabled: true,
    isAllowed: true,
    isPending: false,
    isFetching: false,
    isFetchingNextPage: false,
    hasNextPage: false,
    serverFiltered: false,
    refetch: async () => undefined
  });
}
