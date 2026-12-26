import type { components } from '#lib/management/schema.js';
import { unwrap } from '#lib/management/http.js';
import { apiClient } from '#lib/session/client.js';
import { parseAttributionParam, serializeAttributionRow } from './attributionFilter.js';

export type FilterScope = 'usage' | 'history';
export type SavedViewVisibility = 'personal' | 'project' | 'installation';
export type SavedView = components['schemas']['SavedViewResponse'];
export type SavedViewFilters = components['schemas']['SavedViewFilters'];
export type SavedViewCreateRequest = components['schemas']['SavedViewCreateRequest'];
export type SavedViewUpdateRequest = components['schemas']['SavedViewUpdateRequest'];

export const savedViewKeys = {
  all: ['saved-views'] as const,
  list: (scope: FilterScope) => ['saved-views', scope] as const
};

export async function listSavedViews(scope: FilterScope, signal?: AbortSignal): Promise<SavedView[]> {
  const response = unwrap(await apiClient.GET('/api/v1/saved-views', { params: { query: { scope } }, signal }));
  return response.items;
}

export async function createSavedView(body: SavedViewCreateRequest): Promise<SavedView> {
  return unwrap(await apiClient.POST('/api/v1/saved-views', { body }));
}

export async function updateSavedView(id: string, body: SavedViewUpdateRequest, etag?: string): Promise<SavedView> {
  return unwrap(
    await apiClient.PATCH('/api/v1/saved-views/{saved_view_id}', {
      params: { path: { saved_view_id: id }, header: etag ? { 'If-Match': etag } : undefined },
      body
    })
  );
}

export async function deleteSavedView(id: string, etag?: string): Promise<void> {
  unwrap(
    await apiClient.DELETE('/api/v1/saved-views/{saved_view_id}', {
      params: { path: { saved_view_id: id }, header: etag ? { 'If-Match': etag } : undefined }
    })
  );
}

const SHARED_SCALAR_FIELDS = [
  'route',
  'provider_id',
  'model',
  'api_key_id',
  'project_id',
  'session_id',
  'operation',
  'attribution_key',
  'attribution_value'
] as const;

const USAGE_SCALAR_FIELDS = ['start', 'end', 'dimension', 'granularity', 'metric'] as const;
const HISTORY_SCALAR_FIELDS = [
  'status_class',
  'cache_result',
  'error_class',
  'started_after',
  'started_before',
  'trace_id',
  'request_id'
] as const;

export function searchToSavedViewFilters(scope: FilterScope, search: string): SavedViewFilters {
  const source = new URLSearchParams(search);
  const filters: Record<string, unknown> = {};

  for (const field of SHARED_SCALAR_FIELDS) {
    const val = source.get(field)?.trim();
    if (val) filters[field] = val;
  }

  const rawAttrs = source
    .getAll('attribution')
    .map((v) => v.trim())
    .filter(Boolean);
  if (rawAttrs.length > 0) {
    filters.attributions = rawAttrs.map((raw) => {
      const parsed = parseAttributionParam(raw);
      return parsed.value ? { key: parsed.key, value: parsed.value } : { key: parsed.key };
    });
  }
  const match = source.get('attribution_match')?.trim().toLowerCase();
  if (match === 'any' || match === 'all') {
    filters.attribution_match = match;
  }

  if (scope === 'usage') {
    for (const field of USAGE_SCALAR_FIELDS) {
      const val = source.get(field)?.trim();
      if (val) filters[field] = val;
    }
  } else {
    for (const field of HISTORY_SCALAR_FIELDS) {
      const val = source.get(field)?.trim();
      if (val) filters[field] = val;
    }
    const feedback = source.get('has_feedback');
    if (feedback === 'true' || feedback === 'false') filters.has_feedback = feedback === 'true';
    for (const field of ['feedback_min', 'feedback_max'] as const) {
      const raw = source.get(field)?.trim();
      if (raw && Number.isFinite(Number(raw))) filters[field] = Number(raw);
    }
    const rawCode = source.get('status_code')?.trim();
    if (rawCode && /^\d+$/.test(rawCode)) {
      const code = Number(rawCode);
      if (code >= 100 && code <= 599) {
        filters.status_code = code;
      }
    }
  }

  return filters as SavedViewFilters;
}

export function savedViewFiltersToSearch(scope: FilterScope, filters: SavedViewFilters): string {
  const target = new URLSearchParams();
  const record = filters as Record<string, unknown>;

  const scalarFields =
    scope === 'usage'
      ? [...USAGE_SCALAR_FIELDS, ...SHARED_SCALAR_FIELDS]
      : [...SHARED_SCALAR_FIELDS, ...HISTORY_SCALAR_FIELDS];

  for (const field of scalarFields) {
    const val = record[field];
    if (typeof val === 'string' && val.trim()) {
      target.set(field, val.trim());
    }
  }

  if (scope === 'history') {
    for (const field of ['status_code', 'has_feedback', 'feedback_min', 'feedback_max'] as const) {
      const value = filters[field];
      if (value !== undefined) target.set(field, String(value));
    }
  }

  if (Array.isArray(filters.attributions)) {
    for (const tag of filters.attributions) {
      const serialized = serializeAttributionRow({ key: tag.key, value: tag.value ?? '' });
      if (serialized) target.append('attribution', serialized);
    }
  }

  if (filters.attribution_match === 'any') {
    target.set('attribution_match', 'any');
  }

  const query = target.toString();
  return query ? `?${query}` : '';
}

export function savedViewDirectUrl(
  origin: string,
  pathname: string,
  scope: FilterScope,
  filters: SavedViewFilters
): string {
  const search = savedViewFiltersToSearch(scope, filters);
  return `${origin}${pathname}${search}`;
}

export type SavedViewOptionGroup = { label: 'Personal' | 'Shared'; options: { value: string; label: string }[] };

export function groupSavedViews(views: readonly SavedView[]): SavedViewOptionGroup[] {
  const personal: { value: string; label: string }[] = [];
  const shared: { value: string; label: string }[] = [];

  for (const view of views) {
    if (view.visibility === 'personal') {
      personal.push({ value: view.id, label: view.name });
    } else {
      const scopeTag = view.visibility === 'installation' ? 'Installation' : 'Project';
      shared.push({ value: view.id, label: `${view.name} (${scopeTag})` });
    }
  }

  const groups: SavedViewOptionGroup[] = [];
  if (personal.length > 0) groups.push({ label: 'Personal', options: personal });
  if (shared.length > 0) groups.push({ label: 'Shared', options: shared });
  return groups;
}
