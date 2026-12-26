import { sessionFilterProblem } from '../sessionFilter.js';
import type { RequestFilters } from '#lib/domain/requests/api.js';
import { wholeNumber } from '#lib/editing/validation.js';
import { OPERATION_KINDS } from '#lib/management/enums.js';
import { REQUEST_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import { buildFilterQuery, timeRangeProblem, UUID } from '#lib/listing/filters.js';
import type { FilteredListState } from '#lib/listing/pagination.js';

export const STATUS_CLASSES = ['errors', '4xx', '5xx', '2xx'] as const;
export type StatusClass = (typeof STATUS_CLASSES)[number];
export const CACHE_RESULTS = ['any_hit', 'hit', 'semantic-hit', 'miss', 'bypass'] as const;
export type CacheResultFilter = (typeof CACHE_RESULTS)[number];
export const TRACE_ID = /^[0-9a-f]{32}$/i;

export type RequestForm = {
  route: string;
  providerId: string;
  model: string;
  apiKeyId: string;
  projectId: string;
  sessionId: string;
  attributionKey: string;
  attributionValue: string;
  operation: string;
  statusCode: string;
  statusClass: string;
  cacheResult: string;
  traceId: string;
  requestId: string;
  errorClass: string;
  startedAfter: string;
  startedBefore: string;
  hasFeedback: string;
  feedbackMin: string;
  feedbackMax: string;
};

export type RequestQuery = Omit<RequestFilters, 'cursor'>;
export type RequestListState = FilteredListState<RequestForm, RequestQuery>;

const params = {
  route: 'route',
  providerId: 'provider_id',
  model: 'model',
  apiKeyId: 'api_key_id',
  projectId: 'project_id',
  sessionId: 'session_id',
  attributionKey: 'attribution_key',
  attributionValue: 'attribution_value',
  operation: 'operation',
  statusCode: 'status_code',
  statusClass: 'status_class',
  cacheResult: 'cache_result',
  traceId: 'trace_id',
  requestId: 'request_id',
  errorClass: 'error_class',
  startedAfter: 'started_after',
  startedBefore: 'started_before',
  hasFeedback: 'has_feedback',
  feedbackMin: 'feedback_min',
  feedbackMax: 'feedback_max'
} as const;

export function requestFilters(state: RequestForm, applied?: RequestQuery): RequestQuery {
  const query = buildFilterQuery<RequestForm, RequestQuery>(state, params, {
    limit: REQUEST_PAGE_SIZE,
    timeFields: ['startedAfter', 'startedBefore'],
    applied
  });
  const code = state.statusCode.trim();
  query.status_code = code ? Number(code) : undefined;
  const statusClass = state.statusClass.trim().toLowerCase();
  query.status_class = (STATUS_CLASSES as readonly string[]).includes(statusClass)
    ? (statusClass as StatusClass)
    : undefined;
  const cacheResult = state.cacheResult.trim().toLowerCase();
  query.cache_result = (CACHE_RESULTS as readonly string[]).includes(cacheResult)
    ? (cacheResult as CacheResultFilter)
    : undefined;
  const traceId = state.traceId.trim().toLowerCase();
  query.trace_id = traceId || undefined;
  const hasFeedback = state.hasFeedback.trim().toLowerCase();
  query.has_feedback = hasFeedback === 'true' ? true : hasFeedback === 'false' ? false : undefined;
  const minRaw = state.feedbackMin.trim();
  const minNum = minRaw ? Number(minRaw) : Number.NaN;
  query.feedback_min = minRaw && Number.isFinite(minNum) ? minNum : undefined;
  const maxRaw = state.feedbackMax.trim();
  const maxNum = maxRaw ? Number(maxRaw) : Number.NaN;
  query.feedback_max = maxRaw && Number.isFinite(maxNum) ? maxNum : undefined;
  return query;
}

export function requestProblem(form: RequestForm, fromUrl = false, applied?: RequestQuery): string | null {
  const conflict = sessionFilterProblem(
    form.sessionId.trim(),
    form.attributionKey.trim(),
    form.attributionValue.trim()
  );
  if (conflict) return conflict;
  const operation = form.operation.trim();
  if (operation && !(OPERATION_KINDS as readonly string[]).includes(operation))
    return `Unknown operation: ${form.operation}`;
  const statusCode = form.statusCode.trim();
  const statusClass = form.statusClass.trim().toLowerCase();
  if (statusClass && !(STATUS_CLASSES as readonly string[]).includes(statusClass))
    return `Unknown status class: ${form.statusClass}`;
  if (statusClass && statusCode) return 'Use either a status preset or an exact status code, not both.';
  const cacheResult = form.cacheResult.trim().toLowerCase();
  if (cacheResult && !(CACHE_RESULTS as readonly string[]).includes(cacheResult))
    return `Unknown cache status: ${form.cacheResult}`;
  const statusError = statusCode
    ? wholeNumber(statusCode, { max: 65535 }, `Status code must be an integer from 0 to 65535: ${statusCode}`)
    : undefined;
  if (statusError) return statusError;
  const traceId = form.traceId.trim();
  if (traceId && !TRACE_ID.test(traceId)) return `Trace ID must be a 32-character hexadecimal string: ${traceId}`;
  const requestId = form.requestId.trim();
  if (requestId && !UUID.test(requestId)) return `Request ID must be a valid UUID: ${requestId}`;
  const hasFeedback = form.hasFeedback.trim().toLowerCase();
  if (hasFeedback && hasFeedback !== 'true' && hasFeedback !== 'false')
    return `Unknown feedback filter: ${form.hasFeedback}`;
  const minRaw = form.feedbackMin.trim();
  const maxRaw = form.feedbackMax.trim();
  const minNum = minRaw ? Number(minRaw) : Number.NaN;
  const maxNum = maxRaw ? Number(maxRaw) : Number.NaN;
  if (minRaw && (!Number.isFinite(minNum) || minNum < -10 || minNum > 10))
    return `Feedback min score must be a number from -10 to 10: ${minRaw}`;
  if (maxRaw && (!Number.isFinite(maxNum) || maxNum < -10 || maxNum > 10))
    return `Feedback max score must be a number from -10 to 10: ${maxRaw}`;
  if (minRaw && maxRaw && minNum > maxNum) return 'Feedback min score must be less than or equal to max score.';
  if (hasFeedback === 'false' && (minRaw || maxRaw))
    return 'Feedback score range cannot be combined with Without feedback.';
  return timeRangeProblem(
    form.startedAfter,
    form.startedBefore,
    ['Started after', 'Started before'],
    'Started before must be later than started after.',
    fromUrl,
    [applied?.started_after, applied?.started_before]
  );
}

const requestUrlList = filteredUrlList<RequestForm, RequestQuery>({
  path: 'requests',
  params,
  timeFields: ['startedAfter', 'startedBefore'],
  toQuery: requestFilters,
  problem: requestProblem
});

export const { list: requestList, readForm: readRequestForm, search: requestSearch, url: requestUrl } = requestUrlList;
