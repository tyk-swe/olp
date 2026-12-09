import type { RequestFilters } from '#lib/domain/requests/api.js';
import { wholeNumber } from '#lib/editing/validation.js';
import { OPERATION_KINDS } from '#lib/management/enums.js';
import { REQUEST_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import { preservedTime, rangeProblem, timeProblem, uuidProblem } from '#lib/listing/filters.js';
import type { FilteredListState } from '#lib/listing/pagination.js';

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
  errorClass: string;
  startedAfter: string;
  startedBefore: string;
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
  errorClass: 'error_class',
  startedAfter: 'started_after',
  startedBefore: 'started_before'
} as const;

export function requestFilters(state: RequestForm, applied?: RequestQuery): RequestQuery {
  return {
    limit: REQUEST_PAGE_SIZE,
    route: state.route.trim() || undefined,
    provider_id: state.providerId.trim() || undefined,
    model: state.model.trim() || undefined,
    api_key_id: state.apiKeyId.trim() || undefined,
    project_id: state.projectId.trim() || undefined,
    session_id: state.sessionId.trim() || undefined,
    attribution_key: state.attributionKey.trim() || undefined,
    attribution_value: state.attributionValue.trim() || undefined,
    operation: state.operation.trim() || undefined,
    status_code: state.statusCode ? Number(state.statusCode) : undefined,
    error_class: state.errorClass.trim() || undefined,
    started_after: preservedTime(state.startedAfter, applied?.started_after),
    started_before: preservedTime(state.startedBefore, applied?.started_before)
  };
}

export function requestProblem(form: RequestForm, fromUrl = false, applied?: RequestQuery): string | null {
  const ids = uuidProblem([
    [form.providerId, 'Provider ID'],
    [form.apiKeyId, 'API key ID'],
    [form.projectId, 'Project ID']
  ]);
  if (ids) return ids;
  const session = form.sessionId.trim();
  const attributionKey = form.attributionKey.trim();
  const attributionValue = form.attributionValue.trim();
  if (session && attributionKey && attributionKey !== 'session')
    return 'The session filter conflicts with the attribution key.';
  if (session && attributionValue && attributionValue !== session)
    return 'The session filter conflicts with the attribution value.';
  const operation = form.operation.trim();
  if (operation && !(OPERATION_KINDS as readonly string[]).includes(operation))
    return `Unknown operation: ${form.operation}`;
  const statusError = form.statusCode
    ? wholeNumber(form.statusCode, { max: 65535 }, `Status code must be an integer from 0 to 65535: ${form.statusCode}`)
    : undefined;
  if (statusError) return statusError;
  const times = timeProblem(
    [
      [form.startedAfter, 'Started after'],
      [form.startedBefore, 'Started before']
    ],
    fromUrl
  );
  if (times) return times;
  const query = requestFilters(form, applied);
  return rangeProblem(query.started_after, query.started_before, 'Started before must be later than started after.');
}

const requestUrlList = filteredUrlList<RequestForm, RequestQuery>({
  path: 'requests',
  params,
  timeFields: ['startedAfter', 'startedBefore'],
  toQuery: requestFilters,
  problem: requestProblem
});

export const {
  list: requestList,
  readForm: readRequestForm,
  state: requestState,
  search: requestSearch,
  url: requestUrl
} = requestUrlList;
