import type { MediaJobQuery } from '#lib/features/media/mediaJobListState.js';
import type { components, operations, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, invalidResponseProblem, unwrap, unwrapPage, ifMatch } from '#lib/management/http.js';
import type { CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type MediaJob = components['schemas']['MediaJobItem'];
export type MediaJobFilters = NonNullable<paths['/api/v1/media-jobs']['get']['parameters']['query']>;

export async function listMediaJobs(filters: MediaJobFilters, signal?: AbortSignal): Promise<CursorPage<MediaJob>> {
  return unwrapPage(await apiClient.GET('/api/v1/media-jobs', { params: { query: compactQuery(filters) }, signal }));
}

export async function getMediaJob(jobId: string, signal?: AbortSignal): Promise<MediaJob> {
  return unwrap(await apiClient.GET('/api/v1/media-jobs/{job_id}', { params: { path: { job_id: jobId } }, signal }));
}

export async function refreshMediaJob(jobId: string): Promise<MediaJob> {
  return unwrap(await apiClient.POST('/api/v1/media-jobs/{job_id}/refresh', { params: { path: { job_id: jobId } } }));
}

export async function deleteMediaJob(jobId: string, etag: string): Promise<void> {
  const { error, response } = await apiClient.DELETE('/api/v1/media-jobs/{job_id}', {
    params: { path: { job_id: jobId }, header: ifMatch(etag) }
  });
  ensureOk({ error, response });
}

export type MediaContentVariant = operations['download_media_job_content']['parameters']['query']['variant'];

export async function downloadMediaJobContent(
  jobId: string,
  variant: MediaContentVariant
): Promise<{ blob: Blob; filename: string }> {
  const { data, error, response } = await apiClient.GET('/api/v1/media-jobs/{job_id}/content', {
    params: { path: { job_id: jobId }, query: { variant } },
    parseAs: 'blob'
  });
  if (error || !(data instanceof Blob)) {
    ensureOk({ error: error ?? { message: 'invalid content' }, response });
    throw invalidResponseProblem('The media content response did not include a binary body');
  }
  const disposition = response.headers.get('content-disposition') ?? '';
  const match = /filename="([^"]+)"/.exec(disposition);
  return { blob: data as Blob, filename: match?.[1] ?? `media-${jobId}-${variant}` };
}

const root = ['media-jobs'] as const;

export const mediaJobKeys = {
  all: root,
  pages: () => [...root, 'page'] as const,
  page: (applied: MediaJobQuery, cursor?: string) => [...root, 'page', applied, cursor ?? 'first'] as const,
  detail: (id: string) => [...root, 'detail', id] as const
};
