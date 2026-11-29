import type { ReadonlyURLSearchParams } from '$app/state';
import type { MediaJobFilters } from '#lib/features/media/api.js';
import { MEDIA_JOB_PAGE_SIZE } from '#lib/management/pageSizes.js';
import {
  filteredListState,
  type FilteredListState
} from '#lib/listing/pagination.js';
import {
  formTimeValue,
  preservedTime,
  querySearch,
  rangeProblem,
  readForm,
  timeProblem,
  uuidProblem
} from '#lib/listing/filters.js';
import type { ListUrlSpec } from '#lib/listing/urlSync.svelte.js';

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

export function mediaJobFilters(
  state: MediaJobForm,
  applied?: MediaJobQuery
): MediaJobQuery {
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

export const mediaJobList = filteredListState({
  emptyForm: (): MediaJobForm => ({
    route: '',
    jobState: '',
    lifecycle: '',
    apiKeyId: '',
    providerId: '',
    createdAfter: '',
    createdBefore: ''
  }),
  toQuery: mediaJobFilters
});

export const mediaJobStates = [
  'queued',
  'running',
  'succeeded',
  'failed',
  'cancelled'
];
export const mediaJobLifecycles = [
  'creating',
  'active',
  'create_ambiguous',
  'create_cleanup_pending',
  'delete_pending',
  'deleted'
];

export function mediaJobTone(state: string): 'success' | 'warning' | 'danger' {
  if (state === 'succeeded') return 'success';
  if (state === 'failed' || state === 'cancelled') return 'danger';
  return 'warning';
}

const reconcilingLifecycles = new Set([
  'creating',
  'create_ambiguous',
  'create_cleanup_pending',
  'delete_pending'
]);

export function mediaJobPending(job: {
  state: string;
  lifecycle: string;
}): boolean {
  return (
    job.state === 'queued' ||
    job.state === 'running' ||
    reconcilingLifecycles.has(job.lifecycle)
  );
}

// TanStack Query already skips interval fetches while the page is in the
// background. Returning false for a hidden tab would clear the interval, and
// nothing re-evaluates it when the tab becomes visible again.
export function mediaJobPollInterval(pending: boolean): number | false {
  return pending ? 3_000 : false;
}

export function mediaJobProblem(
  form: MediaJobForm,
  fromUrl = false,
  applied?: MediaJobQuery
): string | null {
  const ids = uuidProblem([
    [form.providerId, 'Provider ID'],
    [form.apiKeyId, 'API key ID']
  ]);
  if (ids) return ids;
  if (form.jobState && !mediaJobStates.includes(form.jobState))
    return `Unknown media-job state: ${form.jobState}`;
  if (form.lifecycle && !mediaJobLifecycles.includes(form.lifecycle))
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
  return rangeProblem(
    query.created_after,
    query.created_before,
    'Created before must be later than created after.'
  );
}

export function readMediaJobForm(
  search: ReadonlyURLSearchParams
): MediaJobForm {
  return readForm<MediaJobForm>(search, params);
}

export function mediaJobState(
  search: ReadonlyURLSearchParams
): MediaJobListState {
  const form = readMediaJobForm(search);
  return {
    ...mediaJobList.empty(),
    ...form,
    applied: mediaJobFilters(form),
    createdAfter: formTimeValue(form.createdAfter),
    createdBefore: formTimeValue(form.createdBefore)
  };
}

export function mediaJobSearch(applied: MediaJobQuery): string {
  return querySearch(applied, Object.values(params));
}

export const mediaJobUrl: ListUrlSpec<MediaJobListState> = {
  path: 'media-jobs',
  state: mediaJobState,
  canonical: (search) => {
    const form = readMediaJobForm(search);
    return mediaJobProblem(form, true)
      ? null
      : mediaJobSearch(mediaJobFilters(form));
  }
};
