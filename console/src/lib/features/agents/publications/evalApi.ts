import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { createHeaders, ensureOk, unwrap } from '#lib/management/http.js';

export type EvalDataset = components['schemas']['EvalDataset'];
export type EvalDatasetWrite = components['schemas']['EvalDatasetWrite'];
export type EvalDatasetItem = components['schemas']['EvalDatasetItem'];
export type EvalDatasetItemWrite = components['schemas']['EvalDatasetItemWrite'];
export type EvalGraderConfig = components['schemas']['EvalGraderConfig'];
export type EvalGraderResult = components['schemas']['EvalGraderResult'];
export type EvalRun = components['schemas']['EvalRun'];
export type EvalRunCreate = components['schemas']['EvalRunCreate'];
export type EvalRunDetail = components['schemas']['EvalRunDetail'];
export type EvalRunResult = components['schemas']['EvalRunResult'];

export const listEvalDatasets = async (projectId?: string) =>
  unwrap(
    await apiClient.GET('/api/v1/evals/datasets', {
      params: { query: projectId ? { project_id: projectId, limit: 100 } : { limit: 100 } }
    })
  );

export const createEvalDataset = async (input: EvalDatasetWrite, requestId: string) =>
  unwrap(await apiClient.POST('/api/v1/evals/datasets', { params: { header: createHeaders(requestId) }, body: input }));

export const deleteEvalDataset = async (datasetId: string, requestId: string) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/evals/datasets/{dataset_id}', {
      params: { path: { dataset_id: datasetId }, header: createHeaders(requestId) }
    })
  );

export const listEvalDatasetItems = async (datasetId: string) =>
  unwrap(
    await apiClient.GET('/api/v1/evals/datasets/{dataset_id}/items', {
      params: { path: { dataset_id: datasetId }, query: { limit: 200 } }
    })
  );

export const createEvalDatasetItem = async (datasetId: string, input: EvalDatasetItemWrite, requestId: string) =>
  unwrap(
    await apiClient.POST('/api/v1/evals/datasets/{dataset_id}/items', {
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

export const listEvalRuns = async (query?: { prompt_id?: string; dataset_id?: string }) =>
  unwrap(await apiClient.GET('/api/v1/evals/runs', { params: { query: { ...query, limit: 50 } } }));

export const createEvalRun = async (input: EvalRunCreate, requestId: string) =>
  unwrap(await apiClient.POST('/api/v1/evals/runs', { params: { header: createHeaders(requestId) }, body: input }));

export const getEvalRun = async (runId: string) =>
  unwrap(await apiClient.GET('/api/v1/evals/runs/{run_id}', { params: { path: { run_id: runId } } }));

export const cancelEvalRun = async (runId: string, requestId: string) =>
  unwrap(
    await apiClient.POST('/api/v1/evals/runs/{run_id}/cancel', {
      params: { path: { run_id: runId }, header: createHeaders(requestId) }
    })
  );
