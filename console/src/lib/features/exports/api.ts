import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, unwrapPage, type CursorPage, createHeaders, ifMatch } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE, DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

type Schemas = components['schemas'];

export type ExportSink = Schemas['ExportSink'];
export type ExportSinkGap = Schemas['ExportSinkGap'];
export type CreateExportSinkInput = Schemas['CreateExportSinkRequest'];
export type UpdateExportSinkInput = Schemas['UpdateExportSinkRequest'];
export type CaptureSinkOption = Schemas['CaptureSinkOption'];
export type CapturePolicy = Schemas['CapturePolicy'];
export type CreateCapturePolicyInput = Schemas['CreateCapturePolicyRequest'];
export type UpdateCapturePolicyInput = Schemas['UpdateCapturePolicyRequest'];
export type CaptureConfiguration = Schemas['CaptureConfiguration'];
export type FocusDataset = Schemas['FocusDataset'];
export type MeteringDelivery = Schemas['MeteringDeliveryLookup'];

export const listExportSinks = (signal?: AbortSignal): Promise<ExportSink[]> =>
  collectCursorPages((cursor) => listExportSinkPage(cursor, signal));

const listExportSinkPage = async (cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/observability/sinks', {
      params: { query: { limit: COLLECTION_PAGE_SIZE, cursor } },
      signal
    })
  );

export const createExportSink = async (input: CreateExportSinkInput, requestId: string): Promise<ExportSink> =>
  unwrap(
    await apiClient.POST('/api/v1/observability/sinks', { params: { header: createHeaders(requestId) }, body: input })
  );

export const updateExportSink = async (sink: ExportSink, input: UpdateExportSinkInput): Promise<ExportSink> =>
  unwrap(
    await apiClient.PATCH('/api/v1/observability/sinks/{export_sink_id}', {
      params: { path: { export_sink_id: sink.export_sink_id }, header: ifMatch(sink.etag) },
      body: input
    })
  );

export const deleteExportSink = async (sink: ExportSink): Promise<void> => {
  ensureOk(
    await apiClient.DELETE('/api/v1/observability/sinks/{export_sink_id}', {
      params: { path: { export_sink_id: sink.export_sink_id }, header: ifMatch(sink.etag) }
    })
  );
};

export const listExportSinkGaps = (sinkId: string, signal?: AbortSignal): Promise<ExportSinkGap[]> =>
  collectCursorPages((cursor) => listExportSinkGapPage(sinkId, cursor, signal));

const listExportSinkGapPage = async (sinkId: string, cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/observability/sinks/{export_sink_id}/gaps', {
      params: { path: { export_sink_id: sinkId }, query: { limit: COLLECTION_PAGE_SIZE, cursor } },
      signal
    })
  );

export const listExportSinkFocusDatasets = async (
  sinkId: string,
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<FocusDataset>> =>
  unwrapPage(
    await apiClient.GET('/api/v1/observability/sinks/{export_sink_id}/focus-datasets', {
      params: { path: { export_sink_id: sinkId }, query: { limit: DEFAULT_PAGE_SIZE, cursor } },
      signal
    })
  );

export const getMeteringDelivery = async (
  sinkId: string,
  attemptId: string,
  signal?: AbortSignal
): Promise<MeteringDelivery> =>
  unwrap(
    await apiClient.GET('/api/v1/observability/sinks/{export_sink_id}/metering-deliveries/{attempt_id}', {
      params: { path: { export_sink_id: sinkId, attempt_id: attemptId } },
      signal
    })
  );

export const getCaptureConfiguration = async (signal?: AbortSignal): Promise<CaptureConfiguration> =>
  unwrap(await apiClient.GET('/api/v1/observability/capture', { signal }));

export const updateCaptureConfiguration = async (
  configuration: CaptureConfiguration,
  input: Schemas['UpdateCaptureConfigurationRequest']
): Promise<CaptureConfiguration> =>
  unwrap(
    await apiClient.PATCH('/api/v1/observability/capture', {
      params: { header: ifMatch(configuration.etag) },
      body: input
    })
  );

export const listCapturePolicies = (signal?: AbortSignal): Promise<CapturePolicy[]> =>
  collectCursorPages((cursor) => listCapturePolicyPage(cursor, signal));

const listCapturePolicyPage = async (cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/observability/capture-policies', {
      params: { query: { limit: COLLECTION_PAGE_SIZE, cursor } },
      signal
    })
  );

export const listCaptureSinkOptions = async (signal?: AbortSignal): Promise<CaptureSinkOption[]> =>
  unwrap(await apiClient.GET('/api/v1/observability/capture-sinks', { signal })).items ?? [];

export const createCapturePolicy = async (input: CreateCapturePolicyInput, requestId: string): Promise<CapturePolicy> =>
  unwrap(
    await apiClient.POST('/api/v1/observability/capture-policies', {
      params: { header: createHeaders(requestId) },
      body: input
    })
  );

export const updateCapturePolicy = async (
  policy: CapturePolicy,
  input: UpdateCapturePolicyInput
): Promise<CapturePolicy> =>
  unwrap(
    await apiClient.PATCH('/api/v1/observability/capture-policies/{capture_policy_id}', {
      params: { path: { capture_policy_id: policy.id }, header: ifMatch(policy.etag) },
      body: input
    })
  );

export const deleteCapturePolicy = async (policy: CapturePolicy): Promise<void> => {
  ensureOk(
    await apiClient.DELETE('/api/v1/observability/capture-policies/{capture_policy_id}', {
      params: { path: { capture_policy_id: policy.id }, header: ifMatch(policy.etag) }
    })
  );
};
