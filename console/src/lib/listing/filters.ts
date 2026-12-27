import type { ReadonlyURLSearchParams } from '$app/state';
import { instant } from '#lib/management/query.js';
import { dateTimeLocalValue } from '#lib/format.js';

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function timeValid(value: string, fromUrl = false): boolean {
  const trimmed = value.trim();
  const match = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2})(\.\d{1,9})?)?(Z|[+-]\d{2}:\d{2})?$/i.exec(
    trimmed
  );
  if (!match || (fromUrl && !match[8])) return false;
  if (instant(trimmed.replace(' ', 'T')) === undefined) return false;
  // Date parsing accepts what it can roll over (2023-02-30, T24:00), so the
  // day-of-month and hour ranges are checked explicitly.
  const [year, month, day, hour] = match.slice(1, 5).map(Number);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return day <= days[month - 1] && hour <= 23;
}

export function preservedTime(value: string, applied?: string): string | undefined {
  const trimmed = value.trim();
  if (applied && trimmed === dateTimeLocalValue(applied)) return applied;
  if (!timeValid(trimmed)) return undefined;
  // The API parses RFC 3339, whose T and Z designators are uppercase.
  const match = /^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2})(?::(\d{2})(\.\d{1,9})?)?(Z|[+-]\d{2}:\d{2})?$/i.exec(trimmed);
  if (match?.[5]) {
    const seconds = match[3] ? `:${match[3]}${match[4] ?? ''}` : ':00';
    return `${match[1]}T${match[2]}${seconds}${match[5].toUpperCase()}`;
  }
  return instant(trimmed.replace(' ', 'T'));
}

export function timeOrder(value: string): string {
  const fraction = /\.(\d+)/.exec(value)?.[1] ?? '';
  return `${new Date(value).toISOString().slice(0, 19)}.${fraction.padEnd(9, '0')}`;
}

export function formTimeValue(value: string): string {
  return timeValid(value, true) ? dateTimeLocalValue(value) : value;
}

export function timeInputType(value: string): 'text' | 'datetime-local' {
  return value && (!timeValid(value) || timeValid(value, true)) ? 'text' : 'datetime-local';
}

export function timeProblem(
  fields: ReadonlyArray<readonly [value: string, label: string]>,
  fromUrl: boolean
): string | null {
  for (const [value, label] of fields) {
    if (value.trim() && !timeValid(value, fromUrl))
      return `${label} must be a valid time${fromUrl ? ' with a timezone' : ''}: ${value}`;
  }
  return null;
}

export function rangeProblem(after: string | undefined, before: string | undefined, message: string): string | null {
  if (!after || !before || timeOrder(after) < timeOrder(before)) return null;
  return message;
}

export function buildFilterQuery<Form extends Record<string, string>, Query extends Record<string, unknown>>(
  form: Form,
  params: { readonly [K in keyof Form]: string },
  options: { limit: number; timeFields: readonly (keyof Form)[]; applied?: Partial<Query> }
): Query {
  const timeFields = new Set<keyof Form>(options.timeFields);
  const query: Record<string, unknown> = { limit: options.limit };
  for (const [field, param] of Object.entries(params) as [keyof Form, string][]) {
    if (timeFields.has(field)) {
      query[param] = preservedTime(form[field], options.applied?.[param as keyof Query] as string | undefined);
    } else {
      query[param] = form[field].trim() || undefined;
    }
  }
  return query as Query;
}

export function filterOptions(
  values: readonly string[],
  current: string,
  formatLabel: (value: string) => string
): Array<{ value: string; label: string }> {
  return [
    ...(current && !values.includes(current) ? [{ value: current, label: current }] : []),
    ...values.map((value) => ({ value, label: formatLabel(value) }))
  ];
}

export function timeRangeProblem(
  afterRaw: string,
  beforeRaw: string,
  labels: readonly [string, string],
  message: string,
  fromUrl: boolean,
  applied?: readonly [string | undefined, string | undefined]
): string | null {
  const times = timeProblem(
    [
      [afterRaw, labels[0]],
      [beforeRaw, labels[1]]
    ],
    fromUrl
  );
  if (times) return times;
  return rangeProblem(preservedTime(afterRaw, applied?.[0]), preservedTime(beforeRaw, applied?.[1]), message);
}

export function readForm<Form extends Record<string, string>>(
  search: ReadonlyURLSearchParams,
  params: { readonly [K in keyof Form]: string }
): Form {
  return Object.fromEntries(
    Object.entries(params).map(([field, name]) => [field, search.get(name)?.trim() ?? ''])
  ) as Form;
}

export function querySearch(
  applied: Record<string, string | number | boolean | readonly string[] | undefined>,
  names: readonly string[]
): string {
  const search = new URLSearchParams();
  for (const name of names) {
    const value = applied[name];
    if (Array.isArray(value)) {
      for (const item of value) if (item) search.append(name, item);
    } else if (value !== undefined && value !== '') search.set(name, String(value));
  }
  return search.toString();
}
