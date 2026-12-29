import { captureResult } from '#lib/editing/result.js';
import { formatDate, formatInteger, stateTitle } from '#lib/format.js';
import { NativeNumber, nativeObject, parseNativeJSON, stringifyNativeJSON, type NativeValue } from '#lib/nativeJson.js';

export type ResponseSummaryItem = {
  key: string;
  label: string;
  value: string;
  mono?: boolean;
  badge?: boolean;
  tone?: 'success' | 'warning' | 'danger' | 'neutral';
};

const priorityKeys = [
  'status',
  'state',
  'id',
  'name',
  'object',
  'model',
  'description',
  'purpose',
  'filename',
  'bytes',
  'created_at',
  'create_time',
  'updated_at',
  'update_time',
  'expires_at',
  'expire_time'
] as const;

const labels: Record<string, string> = {
  status: 'Status',
  state: 'State',
  id: 'ID',
  name: 'Name',
  object: 'Object',
  model: 'Model',
  description: 'Description',
  purpose: 'Purpose',
  filename: 'Filename',
  bytes: 'Size',
  created_at: 'Created',
  create_time: 'Created',
  updated_at: 'Updated',
  update_time: 'Updated',
  expires_at: 'Expires',
  expire_time: 'Expires'
};

const monoKeys = new Set(['id', 'name', 'model', 'filename', 'upstream_id', 'route']);
const badgeKeys = new Set(['status', 'state']);
const timeKeys = new Set(['created_at', 'create_time', 'updated_at', 'update_time', 'expires_at', 'expire_time']);

function badgeTone(raw: string): ResponseSummaryItem['tone'] {
  const normalized = raw.toLowerCase();
  if (['active', 'ready', 'completed', 'succeeded', 'processed', 'created'].includes(normalized)) return 'success';
  if (['failed', 'error', 'deleted', 'not_accepted'].includes(normalized)) return 'danger';
  if (['queued', 'running', 'in_progress', 'validating', 'finalizing', 'cancelling', 'submitting'].includes(normalized))
    return 'warning';
  return 'neutral';
}

function formatTimestamp(value: NativeValue): string | null {
  if (typeof value === 'string') {
    const parsed = Date.parse(value);
    if (!Number.isNaN(parsed)) return formatDate(value);
    return value;
  }
  if (value instanceof NativeNumber) {
    const text = stringifyNativeJSON(value);
    const num = Number(text);
    if (Number.isFinite(num) && num > 1_000_000_000) {
      const millis = num > 1_000_000_000_000 ? num : num * 1000;
      return formatDate(new Date(millis).toISOString());
    }
    return text;
  }
  return null;
}

function formatScalar(key: string, value: NativeValue): string | null {
  if (value === null || value === undefined) return null;
  if (timeKeys.has(key)) return formatTimestamp(value);
  if (key === 'bytes' && value instanceof NativeNumber) {
    const text = stringifyNativeJSON(value);
    const num = Number(text);
    return Number.isFinite(num) ? `${formatInteger(num)} bytes` : text;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (!trimmed) return null;
    return badgeKeys.has(key) ? stateTitle(trimmed) : trimmed;
  }
  if (typeof value === 'boolean') return value ? 'Yes' : 'No';
  if (value instanceof NativeNumber) return stringifyNativeJSON(value);
  if (Array.isArray(value)) return `${value.length} ${value.length === 1 ? 'item' : 'items'}`;
  return null;
}

export function summarizeResourceResponse(text: string): ResponseSummaryItem[] {
  if (!text.trim()) return [];
  const parsed = captureResult(() => parseNativeJSON(text));
  if (!parsed.ok || !nativeObject(parsed.value)) return [];
  const obj = parsed.value;
  const items: ResponseSummaryItem[] = [];
  const seen = new Set<string>();

  const pushKey = (key: string) => {
    if (seen.has(key) || !Object.hasOwn(obj, key)) return;
    const raw = obj[key];
    const formatted = formatScalar(key, raw);
    if (formatted === null) return;
    seen.add(key);
    items.push({
      key,
      label: labels[key] ?? stateTitle(key),
      value: formatted,
      mono: monoKeys.has(key),
      badge: badgeKeys.has(key) && typeof raw === 'string',
      tone: badgeKeys.has(key) && typeof raw === 'string' ? badgeTone(raw) : undefined
    });
  };

  for (const key of priorityKeys) pushKey(key);
  for (const key of Object.keys(obj)) {
    if (items.length >= 8) break;
    pushKey(key);
  }
  return items;
}
