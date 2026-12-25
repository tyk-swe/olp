import type { MediaJobFilters } from '#lib/features/media/api.js';
import { MEDIA_JOB_LIFECYCLES, MEDIA_JOB_STATES } from '#lib/management/enums.js';
import { MEDIA_JOB_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import { buildFilterQuery, timeRangeProblem } from '#lib/listing/filters.js';
import type { FilteredListState } from '#lib/listing/pagination.js';

export type MediaJobForm = {
  route: string;
  jobState: string;
  lifecycle: string;
  apiKeyId: string;
  providerId: string;
  createdAfter: string;
  createdBefore: string;
};

export type MediaJobQuery = Omit<MediaJobFilters, 'cursor'>;
export type MediaJobListState = FilteredListState<MediaJobForm, MediaJobQuery>;

const params = {
  route: 'route',
  jobState: 'state',
  lifecycle: 'lifecycle',
  apiKeyId: 'api_key_id',
  providerId: 'provider_id',
  createdAfter: 'created_after',
  createdBefore: 'created_before'
} as const;

export function mediaJobFilters(state: MediaJobForm, applied?: MediaJobQuery): MediaJobQuery {
  return buildFilterQuery<MediaJobForm, MediaJobQuery>(state, params, {
    limit: MEDIA_JOB_PAGE_SIZE,
    timeFields: ['createdAfter', 'createdBefore'],
    applied
  });
}

export function mediaJobTone(state: string): 'success' | 'warning' | 'danger' {
  if (state === 'succeeded') return 'success';
  if (state === 'failed' || state === 'cancelled') return 'danger';
  return 'warning';
}

const reconcilingLifecycles = new Set(['creating', 'create_ambiguous', 'create_cleanup_pending', 'delete_pending']);

export function mediaJobPending(job: { state: string; lifecycle: string }): boolean {
  return job.state === 'queued' || job.state === 'running' || reconcilingLifecycles.has(job.lifecycle);
}

export const MEDIA_JOB_POLL_INTERVAL = 3_000;

// TanStack Query already skips interval fetches while the page is in the
// background. Returning false for a hidden tab would clear the interval, and
// nothing re-evaluates it when the tab becomes visible again.
export function mediaJobPollInterval(pending: boolean, paused = false): number | false {
  return pending && !paused ? MEDIA_JOB_POLL_INTERVAL : false;
}

export function mediaJobProblem(form: MediaJobForm, fromUrl = false, applied?: MediaJobQuery): string | null {
  if (form.jobState && !(MEDIA_JOB_STATES as readonly string[]).includes(form.jobState))
    return `Unknown media-job state: ${form.jobState}`;
  if (form.lifecycle && !(MEDIA_JOB_LIFECYCLES as readonly string[]).includes(form.lifecycle))
    return `Unknown media-job lifecycle: ${form.lifecycle}`;
  return timeRangeProblem(
    form.createdAfter,
    form.createdBefore,
    ['Created after', 'Created before'],
    'Created before must be later than created after.',
    fromUrl,
    [applied?.created_after, applied?.created_before]
  );
}

const mediaJobUrlList = filteredUrlList<MediaJobForm, MediaJobQuery>({
  path: 'media-jobs',
  params,
  timeFields: ['createdAfter', 'createdBefore'],
  toQuery: mediaJobFilters,
  problem: mediaJobProblem
});

export const {
  list: mediaJobList,
  readForm: readMediaJobForm,
  search: mediaJobSearch,
  url: mediaJobUrl
} = mediaJobUrlList;
