import type { ReadonlyURLSearchParams } from '$app/state';
import { instant } from '#lib/management/query.js';
import { dateTimeLocalValue } from '#lib/format.js';

export const UUID =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function timeValid(value: string, fromUrl = false): boolean {
  const match =
    /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(\.\d{1,9})?)?(Z|[+-]\d{2}:\d{2})?$/i.exec(
      value
    );
  if (!match || (fromUrl && !match[8]) || (match[8] && !match[6])) return false;
  if (instant(value) === undefined) return false;
  // Date parsing accepts what it can roll over (2023-02-30, T24:00), so the
  // day-of-month and hour ranges are checked explicitly.
  const [year, month, day, hour] = match.slice(1, 5).map(Number);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return day <= days[month - 1] && hour <= 23;
}

export function preservedTime(
  value: string,
  applied?: string
): string | undefined {
  value = value.trim();
  if (applied && value === dateTimeLocalValue(applied)) return applied;
  if (!timeValid(value)) return undefined;
  // The API parses RFC 3339, whose T and Z designators are uppercase.
  return /(?:Z|[+-]\d{2}:\d{2})$/i.test(value)
    ? value.toUpperCase()
    : instant(value);
}

export function timeOrder(value: string): string {
  const fraction = /\.(\d+)/.exec(value)?.[1] ?? '';
  return `${new Date(value).toISOString().slice(0, 19)}.${fraction.padEnd(9, '0')}`;
}

export function formTimeValue(value: string): string {
  return timeValid(value, true) ? dateTimeLocalValue(value) : value;
}

export function timeInputType(value: string): 'text' | 'datetime-local' {
  return value && (!timeValid(value) || timeValid(value, true))
    ? 'text'
    : 'datetime-local';
}

export function uuidProblem(
  fields: ReadonlyArray<readonly [value: string, label: string]>
): string | null {
  for (const [value, label] of fields) {
    if (value.trim() && !UUID.test(value.trim()))
      return `${label} must be a UUID: ${value}`;
  }
  return null;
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

export function rangeProblem(
  after: string | undefined,
  before: string | undefined,
  message: string
): string | null {
  if (!after || !before || timeOrder(after) < timeOrder(before)) return null;
  return message;
}

export function readForm<Form extends Record<string, string>>(
  search: ReadonlyURLSearchParams,
  params: { readonly [K in keyof Form]: string }
): Form {
  return Object.fromEntries(
    Object.entries(params).map(([field, name]) => [
      field,
      search.get(name)?.trim() ?? ''
    ])
  ) as Form;
}

export function querySearch(
  applied: Record<string, string | number | undefined>,
  names: readonly string[]
): string {
  const search = new URLSearchParams();
  for (const name of names) {
    const value = applied[name];
    if (value !== undefined && value !== '') search.set(name, String(value));
  }
  return search.toString();
}
