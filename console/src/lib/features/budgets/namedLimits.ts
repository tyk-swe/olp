import type { FieldErrors } from '#lib/editing/validation.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import type { components } from '#lib/management/schema.js';
import {
  keyScopedLimitsInput,
  limitErrors,
  limitForm,
  limitsInput,
  limitsError,
  type LimitForm,
  type LimitKey
} from './limitForm';

type AdmissionLimits = components['schemas']['KeyScopedLimits'];
type NamedLimits = Record<string, AdmissionLimits>;
export type NamedLimitRow = { id: string; name: string; limits: LimitForm };
export type NamedLimitRowError = { name?: string; limits: FieldErrors<LimitKey> };

export const namedLimitEditors = {
  route: { legend: 'Limits by route', label: 'Route slug', item: 'route limit', plural: 'routes', maxEntries: 100 },
  model: { legend: 'Limits by model', label: 'Upstream model', item: 'model limit', plural: 'models', maxEntries: 100 },
  template: { legend: 'Limit templates', label: 'Template name', item: 'template', plural: 'templates', maxEntries: 64 }
} as const;

export type NamedLimitKind = keyof typeof namedLimitEditors;

const VALID_MODEL_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:@/+=-]{0,255}$/;

export function validModelIdentifier(model: string): boolean {
  return VALID_MODEL_ID_RE.test(model);
}

export function namedLimitRow(name = '', limits?: AdmissionLimits): NamedLimitRow {
  return { id: crypto.randomUUID(), name, limits: limitForm(limits) };
}

export function namedLimitForm(value?: NamedLimits | null): NamedLimitRow[] {
  return Object.entries(value ?? {}).map(([name, limits]) => namedLimitRow(name, limits));
}

export function keyScopedNamedLimitsInput(form: NamedLimitRow[]): NamedLimits {
  return Object.fromEntries(form.map((row) => [row.name.trim(), keyScopedLimitsInput(row.limits)]));
}

export function namedLimitsInput(form: NamedLimitRow[]): Record<string, components['schemas']['EndUserLimits']> {
  return Object.fromEntries(form.map((row) => [row.name.trim(), limitsInput(row.limits)]));
}

export function namedLimitRowErrors(form: NamedLimitRow[], kind: NamedLimitKind): Record<string, NamedLimitRowError> {
  const { label } = namedLimitEditors[kind];
  const validName = kind === 'model' ? validModelIdentifier : validRouteSlug;
  const keyScoped = kind === 'route' || kind === 'model';
  const counts = new Map<string, number>();
  for (const row of form) {
    const trimmed = row.name.trim();
    if (trimmed) counts.set(trimmed, (counts.get(trimmed) ?? 0) + 1);
  }
  const result: Record<string, NamedLimitRowError> = {};
  for (const row of form) {
    const trimmed = row.name.trim();
    const nameError = !validName(trimmed)
      ? `Enter a valid ${label.toLowerCase()}.`
      : (counts.get(trimmed) ?? 0) > 1
        ? `Enter a unique ${label.toLowerCase()}.`
        : undefined;
    const fieldErrors = limitErrors(row.limits, keyScoped);
    if (nameError || Object.values(fieldErrors).some(Boolean)) {
      result[row.id] = { ...(nameError ? { name: nameError } : {}), limits: fieldErrors };
    }
  }
  return result;
}

export function namedLimitsError(form: NamedLimitRow[], kind: NamedLimitKind): string {
  const { maxEntries, plural, label } = namedLimitEditors[kind];
  if (form.length > maxEntries) return `Use at most ${maxEntries} ${plural}.`;
  const names = form.map((row) => row.name.trim());
  const validName = kind === 'model' ? validModelIdentifier : validRouteSlug;
  if (names.some((name) => !validName(name)) || new Set(names).size !== names.length)
    return `Enter a unique ${label.toLowerCase()} for every entry.`;
  for (const row of form) {
    const error = limitsError(row.limits, kind === 'route' || kind === 'model');
    if (error) return error;
  }
  return '';
}
