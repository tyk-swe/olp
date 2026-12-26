import type { BatchJobQuery } from '#lib/features/batches/batchJobListState.js';
import type { components, operations, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { createHeaders, ensureOk, invalidResponseProblem, unwrap, unwrapPage } from '#lib/management/http.js';
import type { CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type BatchJob = components['schemas']['BatchJobItem'];
export type BatchJobPreview = components['schemas']['BatchJobPreviewResponse'];
export type BatchJobFilters = NonNullable<paths['/api/v1/batch-jobs']['get']['parameters']['query']>;
export type BatchStreamKind = operations['preview_batch_job_stream']['parameters']['query']['stream'];

export async function listBatchJobs(filters: BatchJobFilters, signal?: AbortSignal): Promise<CursorPage<BatchJob>> {
  return unwrapPage(await apiClient.GET('/api/v1/batch-jobs', { params: { query: compactQuery(filters) }, signal }));
}

export async function getBatchJob(jobId: string, signal?: AbortSignal): Promise<BatchJob> {
  return unwrap(await apiClient.GET('/api/v1/batch-jobs/{job_id}', { params: { path: { job_id: jobId } }, signal }));
}

export async function refreshBatchJob(jobId: string): Promise<BatchJob> {
  return unwrap(await apiClient.POST('/api/v1/batch-jobs/{job_id}/refresh', { params: { path: { job_id: jobId } } }));
}

export async function cancelBatchJob(jobId: string): Promise<BatchJob> {
  return unwrap(await apiClient.POST('/api/v1/batch-jobs/{job_id}/cancel', { params: { path: { job_id: jobId } } }));
}

export async function previewBatchJobStream(
  jobId: string,
  stream: BatchStreamKind,
  limit = 20,
  signal?: AbortSignal
): Promise<BatchJobPreview> {
  return unwrap(
    await apiClient.GET('/api/v1/batch-jobs/{job_id}/preview', {
      params: { path: { job_id: jobId }, query: { stream, limit } },
      signal
    })
  );
}

export async function downloadBatchJobContent(
  jobId: string,
  stream: BatchStreamKind
): Promise<{ blob: Blob; filename: string }> {
  const { data, error, response } = await apiClient.GET('/api/v1/batch-jobs/{job_id}/content', {
    params: { path: { job_id: jobId }, query: { stream } },
    parseAs: 'blob'
  });
  if (error || !(data instanceof Blob)) {
    ensureOk({ error: error ?? { message: 'invalid content' }, response });
    throw invalidResponseProblem('The batch content response did not include a JSONL body.');
  }
  const disposition = response.headers.get('content-disposition') ?? '';
  const match = /filename="([^"]+)"/.exec(disposition);
  return { blob: data as Blob, filename: match?.[1] ?? `batch-${jobId}-${stream}.jsonl` };
}

export async function retryBatchJobFailedLines(jobId: string, idempotencyKey: string): Promise<BatchJob> {
  return unwrap(
    await apiClient.POST('/api/v1/batch-jobs/{job_id}/retry', {
      params: { path: { job_id: jobId }, header: createHeaders(idempotencyKey) }
    })
  );
}

const root = ['batch-jobs'] as const;

export const batchJobKeys = {
  all: root,
  pages: () => [...root, 'page'] as const,
  page: (applied: BatchJobQuery, cursor?: string) => [...root, 'page', applied, cursor ?? 'first'] as const,
  detail: (id: string) => [...root, 'detail', id] as const,
  preview: (id: string, stream: BatchStreamKind, limit: number) => [...root, 'preview', id, stream, limit] as const
};
