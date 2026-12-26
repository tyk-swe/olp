import type { BatchJobFilters } from '#lib/features/batches/api.js';
import { BATCH_JOB_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import type { FilteredListState } from '#lib/listing/pagination.js';

export const BATCH_JOB_STATES = [
  'validating',
  'in_progress',
  'finalizing',
  'completed',
  'failed',
  'expired',
  'cancelling',
  'cancelled',
  'ended'
] as const;

export type BatchJobForm = { route: string; jobState: string; apiKeyId: string; providerId: string };

export type BatchJobQuery = Omit<BatchJobFilters, 'cursor'>;
export type BatchJobListState = FilteredListState<BatchJobForm, BatchJobQuery>;

const params = { route: 'route', jobState: 'state', apiKeyId: 'api_key_id', providerId: 'provider_id' } as const;

export function batchJobFilters(state: BatchJobForm): BatchJobQuery {
  const query: BatchJobQuery = { limit: BATCH_JOB_PAGE_SIZE };
  if (state.route.trim()) query.route = state.route.trim();
  if (state.jobState.trim()) query.state = state.jobState.trim();
  if (state.apiKeyId.trim()) query.api_key_id = state.apiKeyId.trim();
  if (state.providerId.trim()) query.provider_id = state.providerId.trim();
  return query;
}

export function batchJobTone(state: string): 'success' | 'warning' | 'danger' {
  const normalized = state.toLowerCase();
  if (normalized === 'completed' || normalized === 'ended' || normalized === 'settled') return 'success';
  if (normalized === 'failed' || normalized === 'cancelled' || normalized === 'canceled' || normalized === 'expired') {
    return 'danger';
  }
  return 'warning';
}

const terminalStates = new Set(['completed', 'ended', 'failed', 'cancelled', 'canceled', 'expired', 'settled']);

export function batchJobPending(job: { state: string; settlement_state?: string }): boolean {
  if (!terminalStates.has(job.state.toLowerCase())) return true;
  if (job.settlement_state && job.settlement_state !== 'closed' && job.settlement_state !== 'uncertain') {
    return true;
  }
  return false;
}

export const BATCH_JOB_POLL_INTERVAL = 5_000;

export function batchJobPollInterval(pending: boolean, paused = false): number | false {
  return pending && !paused ? BATCH_JOB_POLL_INTERVAL : false;
}

export function batchJobProblem(): string | null {
  return null;
}

const batchJobUrlList = filteredUrlList<BatchJobForm, BatchJobQuery>({
  path: 'batch-jobs',
  params,
  timeFields: [],
  toQuery: batchJobFilters,
  problem: batchJobProblem
});

export const {
  list: batchJobList,
  readForm: readBatchJobForm,
  search: batchJobSearch,
  url: batchJobUrl
} = batchJobUrlList;
