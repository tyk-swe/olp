import type { ReadonlyURLSearchParams } from '$app/state';

export type AttributionMatch = 'all' | 'any';
export type AttributionRow = { key: string; value: string };

export const MAX_ATTRIBUTION_FILTERS = 8;

const ATTRIBUTION_KEY_RE = /^[A-Za-z0-9_][A-Za-z0-9_.:/-]{0,63}$/;
// eslint-disable-next-line no-control-regex -- matches backend internal/domain/attribution/attribution.go valuePattern
const ATTRIBUTION_VALUE_RE = /^[^\x00-\x1f\x7f]{1,256}$/;

export function parseAttributionParam(raw: string): AttributionRow {
  const trimmed = raw.trim();
  const eq = trimmed.indexOf('=');
  if (eq === -1) {
    return { key: trimmed, value: '' };
  }
  return { key: trimmed.slice(0, eq).trim(), value: trimmed.slice(eq + 1).trim() };
}

export function serializeAttributionRow(row: AttributionRow): string | null {
  const key = row.key.trim();
  const value = row.value.trim();
  if (!key && !value) return null;
  return value ? `${key}=${value}` : key;
}

export function normalizeAttributionMatch(raw: string | null | undefined): AttributionMatch {
  return raw?.trim().toLowerCase() === 'any' ? 'any' : 'all';
}

export function readAttributionRows(search: ReadonlyURLSearchParams | URLSearchParams): AttributionRow[] {
  const rows: AttributionRow[] = [];
  for (const raw of search.getAll('attribution')) {
    const trimmed = raw.trim();
    if (!trimmed) continue;
    rows.push(parseAttributionParam(trimmed));
  }
  const legacyKey = search.get('attribution_key')?.trim() ?? '';
  const legacyValue = search.get('attribution_value')?.trim() ?? '';
  if (legacyKey || legacyValue) {
    const exists = rows.some((row) => row.key === legacyKey && row.value === legacyValue);
    if (!exists) {
      rows.unshift({ key: legacyKey, value: legacyValue });
    }
  }
  return rows;
}

export function rowsToAttributionParams(rows: readonly AttributionRow[]): string[] {
  const out: string[] = [];
  for (const row of rows) {
    const serialized = serializeAttributionRow(row);
    if (serialized) out.push(serialized);
  }
  return out;
}

export function attributionRowsProblem(
  rows: readonly AttributionRow[],
  match?: string,
  sessionId?: string
): string | null {
  if (match && match !== 'all' && match !== 'any') {
    return 'Attribution match mode must be all or any.';
  }
  const active = rows.filter((row) => row.key.trim() || row.value.trim());
  if (active.length > MAX_ATTRIBUTION_FILTERS) {
    return `Use at most ${MAX_ATTRIBUTION_FILTERS} attribution filters per query.`;
  }
  const trimmedSession = sessionId?.trim() ?? '';
  for (const row of active) {
    const key = row.key.trim();
    const value = row.value.trim();
    if (value && !key) {
      return 'An attribution value needs its attribution key.';
    }
    if (!ATTRIBUTION_KEY_RE.test(key)) {
      return `Invalid attribution key: ${key}`;
    }
    if (value && !ATTRIBUTION_VALUE_RE.test(value)) {
      return `Invalid attribution value for ${key}.`;
    }
    if (trimmedSession && key === 'session' && value && value !== trimmedSession) {
      return 'The session filter conflicts with the session attribution value.';
    }
  }
  return null;
}
