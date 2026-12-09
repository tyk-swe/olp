import type { MediaJobFilters } from '#lib/features/media/api.js';
import { MEDIA_JOB_LIFECYCLES, MEDIA_JOB_STATES } from '#lib/management/enums.js';
import { MEDIA_JOB_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import { preservedTime, rangeProblem, timeProblem, uuidProblem } from '#lib/listing/filters.js';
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
  return {
    limit: MEDIA_JOB_PAGE_SIZE,
    route: state.route.trim() || undefined,
    state: state.jobState || undefined,
    lifecycle: state.lifecycle || undefined,
    api_key_id: state.apiKeyId.trim() || undefined,
    provider_id: state.providerId.trim() || undefined,
    created_after: preservedTime(state.createdAfter, applied?.created_after),
    created_before: preservedTime(state.createdBefore, applied?.created_before)
  };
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

// TanStack Query already skips interval fetches while the page is in the
// background. Returning false for a hidden tab would clear the interval, and
// nothing re-evaluates it when the tab becomes visible again.
export function mediaJobPollInterval(pending: boolean): number | false {
  return pending ? 3_000 : false;
}

export function mediaJobProblem(form: MediaJobForm, fromUrl = false, applied?: MediaJobQuery): string | null {
  const ids = uuidProblem([
    [form.providerId, 'Provider ID'],
    [form.apiKeyId, 'API key ID']
  ]);
  if (ids) return ids;
  if (form.jobState && !(MEDIA_JOB_STATES as readonly string[]).includes(form.jobState))
    return `Unknown media-job state: ${form.jobState}`;
  if (form.lifecycle && !(MEDIA_JOB_LIFECYCLES as readonly string[]).includes(form.lifecycle))
    return `Unknown media-job lifecycle: ${form.lifecycle}`;
  const times = timeProblem(
    [
      [form.createdAfter, 'Created after'],
      [form.createdBefore, 'Created before']
    ],
    fromUrl
  );
  if (times) return times;
  const query = mediaJobFilters(form, applied);
  return rangeProblem(query.created_after, query.created_before, 'Created before must be later than created after.');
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
  state: mediaJobState,
  search: mediaJobSearch,
  url: mediaJobUrl
} = mediaJobUrlList;
