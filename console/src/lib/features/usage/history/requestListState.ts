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
import { customFilteredUrlList } from '#lib/listing/filteredUrlList.svelte.js';
import { buildFilterQuery, readForm, querySearch, timeRangeProblem, UUID } from '#lib/listing/filters.js';
import type { FilteredListState } from '#lib/listing/pagination.js';

export const REQUEST_VIEWS = ['requests', 'traces', 'sessions'] as const;
export type RequestView = (typeof REQUEST_VIEWS)[number];
export type RequestReturnView = 'sessions';
export const STATUS_CLASSES = ['errors', '4xx', '5xx', '2xx'] as const;
export type StatusClass = (typeof STATUS_CLASSES)[number];
export const CACHE_RESULTS = ['any_hit', 'hit', 'semantic-hit', 'miss', 'bypass'] as const;
export type CacheResultFilter = (typeof CACHE_RESULTS)[number];
export const GUARDRAIL_OUTCOMES = [
  'passed',
  'blocked',
  'redacted',
  'masked',
  'annotated',
  'monitored',
  'failed_open',
  'failed_closed',
  'skipped'
] as const;
export type GuardrailOutcomeFilter = (typeof GUARDRAIL_OUTCOMES)[number];
export const GUARDRAIL_ID = /^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$/;
export const TRACE_ID = /^[0-9a-f]{32}$/i;

export type RequestQuery = Omit<RequestFilters, 'cursor'> & { view?: RequestView; from?: RequestReturnView };

export function apiRequestFilters(query: RequestQuery): Omit<RequestFilters, 'cursor'> {
  const filters: RequestQuery = { ...query };
  delete filters.view;
  delete filters.from;
  return filters;
}

const scalarParams = {
  view: 'view',
  from: 'from',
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
  feedbackMax: 'feedback_max',
  search: 'search',
  hasPayload: 'has_payload',
  guardrailId: 'guardrail_id',
  guardrailOutcome: 'guardrail_outcome'
} as const satisfies Record<string, keyof RequestQuery>;

const timeFields = ['startedAfter', 'startedBefore'] as const;

type ScalarRequestForm = Record<keyof typeof scalarParams, string>;
export type RequestForm = ScalarRequestForm & { attributions: AttributionRow[]; attributionMatch: AttributionMatch };
export type RequestListState = FilteredListState<RequestForm, RequestQuery>;

export function readRequestForm(search: ReadonlyURLSearchParams): RequestForm {
  const scalar = readForm<ScalarRequestForm>(search, scalarParams);
  const attributions = readAttributionRows(search);
  return { ...scalar, attributions, attributionMatch: normalizeAttributionMatch(search.get('attribution_match')) };
}

export function requestFilters(state: RequestForm, applied?: RequestQuery): RequestQuery {
  const query = buildFilterQuery<ScalarRequestForm, RequestQuery>(state, scalarParams, {
    limit: REQUEST_PAGE_SIZE,
    timeFields,
    applied
  });
  const view = state.view.trim().toLowerCase();
  query.view = view === 'traces' || view === 'sessions' ? view : undefined;
  const from = state.from.trim().toLowerCase();
  query.from = !query.view && query.session_id && from === 'sessions' ? 'sessions' : undefined;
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
  const search = state.search.trim();
  query.search = search || undefined;
  const hasPayload = state.hasPayload.trim().toLowerCase();
  query.has_payload = hasPayload === 'true' ? true : hasPayload === 'false' ? false : undefined;
  const guardrailId = state.guardrailId.trim();
  query.guardrail_id = guardrailId || undefined;
  const guardrailOutcome = state.guardrailOutcome.trim().toLowerCase();
  query.guardrail_outcome = (GUARDRAIL_OUTCOMES as readonly string[]).includes(guardrailOutcome)
    ? (guardrailOutcome as GuardrailOutcomeFilter)
    : undefined;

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
  } else {
    query.attribution = undefined;
    query.attribution_match = undefined;
    query.attribution_key = undefined;
    query.attribution_value = undefined;
  }

  return query;
}

export function requestProblem(form: RequestForm, fromUrl = false, applied?: RequestQuery): string | null {
  const view = form.view.trim().toLowerCase();
  if (view && !(REQUEST_VIEWS as readonly string[]).includes(view)) return `Unknown view: ${form.view}`;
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
  const search = form.search.trim();
  if (search.length > 200) return 'Payload search must be at most 200 characters.';
  const hasPayload = form.hasPayload.trim().toLowerCase();
  if (hasPayload && hasPayload !== 'true' && hasPayload !== 'false')
    return `Unknown local payload filter: ${form.hasPayload}`;
  if (hasPayload === 'false' && search) return 'Payload search cannot be combined with Without local payload.';
  const guardrailId = form.guardrailId.trim();
  if (guardrailId && !GUARDRAIL_ID.test(guardrailId)) return `Invalid guardrail ID: ${form.guardrailId}`;
  const guardrailOutcome = form.guardrailOutcome.trim().toLowerCase();
  if (guardrailOutcome && !(GUARDRAIL_OUTCOMES as readonly string[]).includes(guardrailOutcome))
    return `Unknown guardrail outcome: ${form.guardrailOutcome}`;
  return timeRangeProblem(
    form.startedAfter,
    form.startedBefore,
    ['Started after', 'Started before'],
    'Started before must be later than started after.',
    fromUrl,
    [applied?.started_after, applied?.started_before]
  );
}

const ALLOWED_REQUEST_SEARCH_KEYS = new Set<string>([
  ...Object.values(scalarParams),
  'attribution',
  'attribution_match'
]);

const URL_SCHEME_PREFIX = /^[a-z][a-z0-9+.-]*:/i;

export function sessionDrilldownSearch(
  applied: RequestQuery,
  sessionId: string,
  options?: { fromSessions?: boolean }
): string {
  const next: RequestQuery = {
    ...applied,
    view: undefined,
    session_id: sessionId,
    from: options?.fromSessions ? 'sessions' : undefined
  };
  if (next.attribution_key === 'session' && next.attribution_value && next.attribution_value !== sessionId) {
    next.attribution_key = undefined;
    next.attribution_value = undefined;
  }
  if (next.attribution) {
    const filtered = next.attribution.filter((entry) => {
      const eq = entry.indexOf('=');
      if (eq === -1) return true;
      const key = entry.slice(0, eq).trim();
      const value = entry.slice(eq + 1).trim();
      return !(key === 'session' && value && value !== sessionId);
    });
    next.attribution = filtered.length > 0 ? filtered : undefined;
    if (filtered.length <= 1) next.attribution_match = undefined;
  }
  return requestSearch(next);
}

export function sessionsReturnSearch(applied: RequestQuery): string {
  const next: RequestQuery = { ...applied, view: 'sessions', session_id: undefined, from: undefined };
  return requestSearch(next);
}

export function traceWaterfallSearch(options?: { projectId?: string; returnSearch?: string }): string {
  const params = new URLSearchParams();
  const projectId = options?.projectId?.trim();
  if (projectId) params.set('project_id', projectId);
  const returnSearch = options?.returnSearch?.trim();
  if (returnSearch) params.set('return', returnSearch);
  return params.toString();
}

export function parseRequestsReturnLink(raw: string | null | undefined): { search: string; label: string } | null {
  if (raw == null) return null;
  const trimmed = raw.trim().replace(/^\?/, '');
  if (trimmed === '') {
    return { search: '', label: 'Back to requests' };
  }
  if (
    trimmed.startsWith('/') ||
    trimmed.startsWith('\\') ||
    trimmed.includes('://') ||
    URL_SCHEME_PREFIX.test(trimmed) ||
    /[\r\n]/.test(trimmed)
  ) {
    return null;
  }
  const params = new URLSearchParams(trimmed);
  for (const key of params.keys()) {
    if (!ALLOWED_REQUEST_SEARCH_KEYS.has(key)) return null;
  }
  const form = readRequestForm(params);
  if (requestProblem(form, true)) return null;
  const query = requestFilters(form);
  const normalized = requestSearch(query);
  const label =
    query.view === 'traces' ? 'Back to traces' : query.view === 'sessions' ? 'Back to sessions' : 'Back to requests';
  return { search: normalized, label };
}

export const {
  list: requestList,
  url: requestUrl,
  search: requestSearch
} = customFilteredUrlList<RequestForm, RequestQuery>({
  path: 'requests',
  read: readRequestForm,
  search: (applied) => querySearch(applied, [...Object.values(scalarParams), 'attribution', 'attribution_match']),
  timeFields,
  toQuery: requestFilters,
  problem: requestProblem
});
