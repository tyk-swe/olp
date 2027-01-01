import type { RequestFilters } from '#lib/domain/requests/api.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type RequestDetail = components['schemas']['RequestDetailResponse'];
export type RequestPayload = components['schemas']['RequestPayloadResponse'];
export type RequestAttempt = components['schemas']['AttemptResponse'];
export type RequestFeedbackEntry = components['schemas']['RequestFeedbackEntry'];
export type CreateRequestFeedbackRequest = components['schemas']['CreateRequestFeedbackRequest'];
export type UpdateFeedbackRequest = components['schemas']['UpdateFeedbackRequest'];
export type JsonlExportFormat = 'eval_record' | 'openai_messages';

export async function getRequest(requestId: string, signal?: AbortSignal): Promise<RequestDetail> {
  return unwrap(
    await apiClient.GET('/api/v1/requests/{request_id}', { params: { path: { request_id: requestId } }, signal })
  );
}

export async function getRequestPayload(requestId: string, signal?: AbortSignal): Promise<RequestPayload> {
  return unwrap(
    await apiClient.GET('/api/v1/requests/{request_id}/payload', {
      params: { path: { request_id: requestId } },
      signal
    })
  );
}

export async function exportRequestsCsv(
  filters: Omit<RequestFilters, 'cursor' | 'limit'>,
  signal?: AbortSignal
): Promise<string> {
  return unwrap(
    await apiClient.GET('/api/v1/requests/export.csv', {
      params: { query: compactQuery(filters) },
      parseAs: 'text',
      signal
    })
  ) as string;
}

export async function exportRequestsJsonl(
  filters: Omit<RequestFilters, 'cursor' | 'limit'>,
  format: JsonlExportFormat = 'eval_record',
  signal?: AbortSignal
): Promise<string> {
  return unwrap(
    await apiClient.GET('/api/v1/requests/export.jsonl', {
      params: { query: compactQuery({ ...filters, format }) },
      parseAs: 'text',
      signal
    })
  ) as string;
}

export async function createRequestFeedback(
  requestId: string,
  body: CreateRequestFeedbackRequest
): Promise<RequestFeedbackEntry> {
  return unwrap(
    await apiClient.POST('/api/v1/requests/{request_id}/feedback', {
      params: { path: { request_id: requestId } },
      body
    })
  );
}

export async function updateFeedback(feedbackId: string, body: UpdateFeedbackRequest): Promise<RequestFeedbackEntry> {
  return unwrap(
    await apiClient.PATCH('/api/v1/feedback/{feedback_id}', { params: { path: { feedback_id: feedbackId } }, body })
  );
}

export async function deleteFeedback(feedbackId: string): Promise<void> {
  ensureOk(await apiClient.DELETE('/api/v1/feedback/{feedback_id}', { params: { path: { feedback_id: feedbackId } } }));
}
