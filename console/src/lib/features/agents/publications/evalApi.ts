import { queryOptions, type QueryClient } from '@tanstack/svelte-query';
import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { createHeaders, ensureOk, unwrap } from '#lib/management/http.js';

export type EvalDataset = components['schemas']['EvalDataset'];
export type EvalDatasetWrite = components['schemas']['EvalDatasetWrite'];
export type EvalDatasetItem = components['schemas']['EvalDatasetItem'];
export type EvalDatasetItemWrite = components['schemas']['EvalDatasetItemWrite'];
export type EvalDatasetBulkImportRequest = components['schemas']['EvalDatasetBulkImportRequest'];
export type EvalDatasetBulkImportResponse = components['schemas']['EvalDatasetBulkImportResponse'];
export type EvalDatasetLogFilters = components['schemas']['EvalDatasetLogFilters'];
export type EvalDatasetImportFromLogsRequest = components['schemas']['EvalDatasetImportFromLogsRequest'];
export type EvalDatasetImportFromLogsResponse = components['schemas']['EvalDatasetImportFromLogsResponse'];
export type EvalGraderConfig = components['schemas']['EvalGraderConfig'];
export type EvalGraderResult = components['schemas']['EvalGraderResult'];
export type EvalRun = components['schemas']['EvalRun'];
export type EvalRunCreate = components['schemas']['EvalRunCreate'];
export type EvalRunDetail = components['schemas']['EvalRunDetail'];
export type EvalRunResult = components['schemas']['EvalRunResult'];
export type EvalRunDiff = components['schemas']['EvalRunDiff'];
export type EvalRunDiffSummary = components['schemas']['EvalRunDiffSummary'];
export type EvalRunDiffItem = components['schemas']['EvalRunDiffItem'];
export type EvalRunDiffGrader = components['schemas']['EvalRunDiffGrader'];
export type EvalRunDiffStatus = 'all' | 'changed' | 'regressed' | 'improved' | 'unchanged';

export const listEvalDatasets = async (projectId?: string, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET('/api/v1/evals/datasets', {
      params: { query: projectId ? { project_id: projectId, limit: 100 } : { limit: 100 } },
      signal
    })
  );

export const createEvalDataset = async (input: EvalDatasetWrite, requestId: string) =>
  unwrap(await apiClient.POST('/api/v1/evals/datasets', { params: { header: createHeaders(requestId) }, body: input }));

export const listEvalDatasetItems = async (datasetId: string, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET('/api/v1/evals/datasets/{dataset_id}/items', {
      params: { path: { dataset_id: datasetId } },
      signal
    })
  );

export const createEvalDatasetItem = async (datasetId: string, input: EvalDatasetItemWrite, requestId: string) =>
  unwrap(
    await apiClient.POST('/api/v1/evals/datasets/{dataset_id}/items', {
      params: { path: { dataset_id: datasetId }, header: createHeaders(requestId) },
      body: input
    })
  );

export const importEvalDatasetItems = async (
  datasetId: string,
  input: EvalDatasetBulkImportRequest,
  requestId: string
): Promise<EvalDatasetBulkImportResponse> =>
  unwrap(
    await apiClient.POST('/api/v1/evals/datasets/{dataset_id}/items/import', {
      params: { path: { dataset_id: datasetId }, header: createHeaders(requestId) },
      body: input
    })
  );

export const exportEvalDatasetJsonl = async (datasetId: string, signal?: AbortSignal): Promise<string> =>
  unwrap(
    await apiClient.GET('/api/v1/evals/datasets/{dataset_id}/export.jsonl', {
      params: { path: { dataset_id: datasetId } },
      signal,
      parseAs: 'text'
    })
  ) as string;

export const importEvalDatasetItemsFromLogs = async (
  datasetId: string,
  input: EvalDatasetImportFromLogsRequest,
  requestId: string
): Promise<EvalDatasetImportFromLogsResponse> =>
  unwrap(
    await apiClient.POST('/api/v1/evals/datasets/{dataset_id}/items/from-logs', {
      params: { path: { dataset_id: datasetId }, header: createHeaders(requestId) },
      body: input
    })
  );

export const deleteEvalDatasetItem = async (datasetId: string, itemId: string, requestId: string) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/evals/datasets/{dataset_id}/items/{item_id}', {
      params: { path: { dataset_id: datasetId, item_id: itemId }, header: createHeaders(requestId) }
    })
  );

export const listEvalRuns = async (query?: { prompt_id?: string; dataset_id?: string }, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/evals/runs', { params: { query: { ...query, limit: 50 } }, signal }));

export const createEvalRun = async (input: EvalRunCreate, requestId: string) =>
  unwrap(await apiClient.POST('/api/v1/evals/runs', { params: { header: createHeaders(requestId) }, body: input }));

export const getEvalRun = async (runId: string, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/evals/runs/{run_id}', { params: { path: { run_id: runId } }, signal }));

export const compareEvalRuns = async (
  runId: string,
  compareTo: string,
  status?: EvalRunDiffStatus,
  signal?: AbortSignal
): Promise<EvalRunDiff> =>
  unwrap(
    await apiClient.GET('/api/v1/evals/runs/{run_id}/diff', {
      params: {
        path: { run_id: runId },
        query: status ? { compare_to: compareTo, status } : { compare_to: compareTo }
      },
      signal
    })
  );

export const exportEvalRunCsv = async (runId: string, signal?: AbortSignal): Promise<string> =>
  unwrap(
    await apiClient.GET('/api/v1/evals/runs/{run_id}/export.csv', {
      params: { path: { run_id: runId } },
      signal,
      parseAs: 'text'
    })
  ) as string;

export const exportEvalRunJsonl = async (runId: string, signal?: AbortSignal): Promise<string> => {
  const fetched = await apiClient.GET('/api/v1/evals/runs/{run_id}/export.jsonl', {
    params: { path: { run_id: runId } },
    signal,
    parseAs: 'text'
  });
  ensureOk(fetched);
  // A run without results yet exports as an empty body, which the client reports as no data.
  return (fetched.data as string | undefined) ?? '';
};

export const cancelEvalRun = async (runId: string, requestId: string) =>
  unwrap(
    await apiClient.POST('/api/v1/evals/runs/{run_id}/cancel', {
      params: { path: { run_id: runId }, header: createHeaders(requestId) }
    })
  );

const evalRoot = ['prompt-evals'] as const;

export const EVAL_RUN_POLL_INTERVAL_MS = 3_000;

export function isEvalRunActive(status: string | null | undefined): boolean {
  return status === 'queued' || status === 'running';
}

export const evalKeys = {
  root: evalRoot,
  datasets: (projectId?: string) => [...evalRoot, 'datasets', projectId || 'all'] as const,
  datasetItems: (datasetId: string) => [...evalRoot, 'datasets', datasetId, 'items'] as const,
  runs: (promptId: string) => [...evalRoot, 'runs', promptId] as const,
  run: (runId: string) => [...evalRoot, 'run', runId] as const,
  runDiff: (runId: string, compareTo: string) => [...evalRoot, 'run-diff', runId, compareTo] as const
};

export const evalQueries = {
  datasets: (projectId?: string) => {
    const scope = projectId || undefined;
    return queryOptions({
      queryKey: evalKeys.datasets(scope),
      queryFn: ({ signal }) => listEvalDatasets(scope, signal)
    });
  },
  datasetItems: (datasetId: string) =>
    queryOptions({
      queryKey: evalKeys.datasetItems(datasetId),
      queryFn: ({ signal }) => listEvalDatasetItems(datasetId, signal)
    }),
  runs: (promptId: string) =>
    queryOptions({
      queryKey: evalKeys.runs(promptId),
      queryFn: ({ signal }) => listEvalRuns({ prompt_id: promptId }, signal)
    }),
  run: (runId: string) =>
    queryOptions({ queryKey: evalKeys.run(runId), queryFn: ({ signal }) => getEvalRun(runId, signal) }),
  runDiff: (runId: string, compareTo: string) =>
    queryOptions({
      queryKey: evalKeys.runDiff(runId, compareTo),
      queryFn: ({ signal }) => compareEvalRuns(runId, compareTo, 'all', signal)
    })
};

export function recordCreatedEvalDataset(
  queryClient: QueryClient,
  created: EvalDataset,
  activeProjectId?: string
): void {
  const prependExisting = (prev: { items: EvalDataset[] } | undefined) =>
    prev ? { items: [created, ...prev.items.filter((item) => item.id !== created.id)] } : prev;
  const activeScope = activeProjectId || undefined;
  const targetScope = created.project_id || activeScope;

  const activeKey = evalKeys.datasets(activeScope);
  queryClient.setQueryData<{ items: EvalDataset[] }>(activeKey, (prev) => ({
    items: [created, ...(prev?.items.filter((item) => item.id !== created.id) ?? [])]
  }));

  const keysToSync = [evalKeys.datasets(), ...(targetScope ? [evalKeys.datasets(targetScope)] : [])];
  for (const queryKey of keysToSync) {
    queryClient.setQueryData<{ items: EvalDataset[] }>(queryKey, prependExisting);
    void queryClient.invalidateQueries({ queryKey, exact: true, refetchType: 'none' });
  }
}
