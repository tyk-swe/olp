import { createContext } from 'svelte';
import type { ReadonlyURLSearchParams } from '$app/state';
import {
  attributionRowsProblem,
  normalizeAttributionMatch,
  readAttributionRows,
  rowsToAttributionParams,
  type AttributionMatch,
  type AttributionRow
} from '../attributionFilter.js';
import { sessionFilterProblem } from '../sessionFilter.js';
import type { RequestFilters } from '#lib/domain/requests/api.js';
import { wholeNumber } from '#lib/editing/validation.js';
import { OPERATION_KINDS } from '#lib/management/enums.js';
import { REQUEST_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { buildFilterQuery, formTimeValue, readForm, timeRangeProblem, UUID } from '#lib/listing/filters.js';
import { emptyCursorHistory, type FilteredListState } from '#lib/listing/pagination.js';
import type { ListUrlSpec } from '#lib/listing/urlSync.svelte.js';

export const STATUS_CLASSES = ['errors', '4xx', '5xx', '2xx'] as const;
export type StatusClass = (typeof STATUS_CLASSES)[number];
export const CACHE_RESULTS = ['any_hit', 'hit', 'semantic-hit', 'miss', 'bypass'] as const;
export type CacheResultFilter = (typeof CACHE_RESULTS)[number];
export const TRACE_ID = /^[0-9a-f]{32}$/i;

type ScalarRequestForm = {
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
};

export type RequestForm = ScalarRequestForm & { attributions: AttributionRow[]; attributionMatch: AttributionMatch };

export type RequestQuery = Omit<RequestFilters, 'cursor'>;
export type RequestListState = FilteredListState<RequestForm, RequestQuery>;

const scalarParams = {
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
  startedBefore: 'started_before'
} as const;

export function readRequestForm(search: ReadonlyURLSearchParams): RequestForm {
  const scalar = readForm<ScalarRequestForm>(search, scalarParams);
  const rawRepeated = search.getAll('attribution').filter((v) => v.trim() !== '');
  const attributions = rawRepeated.length > 0 ? readAttributionRows(search) : readAttributionRows(search);
  return { ...scalar, attributions, attributionMatch: normalizeAttributionMatch(search.get('attribution_match')) };
}

export function requestFilters(state: RequestForm, applied?: RequestQuery): RequestQuery {
  const query = buildFilterQuery<ScalarRequestForm, RequestQuery>(state, scalarParams, {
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

  const activeRows = state.attributions.filter((row) => row.key.trim() || row.value.trim());
  const legacyKey = state.attributionKey.trim();
  const legacyValue = state.attributionValue.trim();

  if (
    activeRows.length === 1 &&
    legacyKey &&
    activeRows[0].key.trim() === legacyKey &&
    activeRows[0].value.trim() === legacyValue
  ) {
    query.attribution_key = legacyKey;
    query.attribution_value = legacyValue || undefined;
    query.attribution = undefined;
    query.attribution_match = undefined;
  } else if (activeRows.length > 0) {
    query.attribution = rowsToAttributionParams(activeRows);
    query.attribution_match = activeRows.length > 1 && state.attributionMatch === 'any' ? 'any' : undefined;
    query.attribution_key = undefined;
    query.attribution_value = undefined;
  } else if (legacyKey || legacyValue) {
    query.attribution_key = legacyKey || undefined;
    query.attribution_value = legacyValue || undefined;
    query.attribution = undefined;
    query.attribution_match = undefined;
  } else {
    query.attribution = undefined;
    query.attribution_match = undefined;
    query.attribution_key = undefined;
    query.attribution_value = undefined;
  }

  return query;
}

export function requestProblem(form: RequestForm, fromUrl = false, applied?: RequestQuery): string | null {
  const activeRows = form.attributions.filter((row) => row.key.trim() || row.value.trim());
  if (activeRows.length > 0) {
    const attrErr = attributionRowsProblem(activeRows, form.attributionMatch, form.sessionId);
    if (attrErr) return attrErr;
  } else {
    const conflict = sessionFilterProblem(
      form.sessionId.trim(),
      form.attributionKey.trim(),
      form.attributionValue.trim()
    );
    if (conflict) return conflict;
  }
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
  return timeRangeProblem(
    form.startedAfter,
    form.startedBefore,
    ['Started after', 'Started before'],
    'Started before must be later than started after.',
    fromUrl,
    [applied?.started_after, applied?.started_before]
  );
}

export function requestSearch(applied: RequestQuery): string {
  const search = new URLSearchParams();
  for (const name of Object.values(scalarParams)) {
    const value = applied[name as keyof RequestQuery];
    if (value !== undefined && value !== '' && !Array.isArray(value)) {
      search.set(name, String(value));
    }
  }
  if (applied.attribution && applied.attribution.length > 0) {
    for (const entry of applied.attribution) {
      if (entry) search.append('attribution', entry);
    }
  }
  if (applied.attribution_match === 'any') {
    search.set('attribution_match', 'any');
  }
  return search.toString();
}

const [getList, setList] = createContext<RequestListState>();

export const requestList = { get: getList, set: setList };

export const requestUrl: ListUrlSpec<RequestListState> = {
  path: 'requests',
  state: (search: ReadonlyURLSearchParams): RequestListState => {
    const form = readRequestForm(search);
    return {
      ...emptyCursorHistory(),
      ...form,
      applied: requestFilters(form),
      startedAfter: formTimeValue(form.startedAfter),
      startedBefore: formTimeValue(form.startedBefore)
    };
  },
  search: (params: ReadonlyURLSearchParams) => {
    const form = readRequestForm(params);
    return requestProblem(form, true) ? null : requestSearch(requestFilters(form));
  }
};
