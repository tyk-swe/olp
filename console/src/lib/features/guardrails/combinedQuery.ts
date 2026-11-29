type Loadable = {
  isPending: boolean;
  isError: boolean;
  error: unknown;
  data: unknown;
  refetch: () => Promise<unknown>;
};

export function combinedQuery(queries: readonly Loadable[]) {
  const states = queries.map((query) => ({
    query,
    isPending: query.isPending,
    isError: query.isError,
    error: query.error,
    isLoaded: query.data !== undefined
  }));
  const failed = states.filter((state) => state.isError);
  return {
    isPending: states.some((state) => state.isPending),
    isError: failed.length > 0,
    isRefetchError:
      failed.length > 0 && failed.every((state) => state.isLoaded),
    error: failed[0]?.error,
    refetch: () => Promise.all(failed.map((state) => state.query.refetch()))
  };
}
