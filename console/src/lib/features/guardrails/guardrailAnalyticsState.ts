import { resolve } from '$app/paths';
import type { Path } from '$app/types';
import type { StatusTone } from '#lib/components/StatusBadge.svelte';
import type {
  GuardrailAnalyticsFilters,
  GuardrailBreakdownDimension,
  GuardrailOutcomeCounts
} from '#lib/domain/usage/api.js';
import { dateTimeLocalValue } from '#lib/format.js';

export type GuardrailOutcomeKey = keyof GuardrailOutcomeCounts;
export type GuardrailAnalyticsRangePreset = '24h' | '7d' | '30d' | '90d' | 'custom';
export type GuardrailAnalyticsChartMetric = 'triggered' | 'evaluated' | 'trigger_rate' | 'p95_latency';

export interface GuardrailOutcomeMeta {
  readonly key: GuardrailOutcomeKey;
  readonly label: string;
  readonly tone: StatusTone;
}

export const GUARDRAIL_OUTCOME_META: readonly GuardrailOutcomeMeta[] = [
  { key: 'monitored', label: 'Monitored', tone: 'accent' },
  { key: 'blocked', label: 'Blocked', tone: 'danger' },
  { key: 'redacted', label: 'Redacted', tone: 'warning' },
  { key: 'masked', label: 'Masked', tone: 'warning' },
  { key: 'annotated', label: 'Annotated', tone: 'accent' },
  { key: 'failed_open', label: 'Failed open', tone: 'warning' },
  { key: 'failed_closed', label: 'Failed closed', tone: 'danger' },
  { key: 'passed', label: 'Passed', tone: 'success' },
  { key: 'skipped', label: 'Skipped', tone: 'neutral' }
] as const;

export const GUARDRAIL_OUTCOME_BY_KEY: Record<GuardrailOutcomeKey, GuardrailOutcomeMeta> = Object.fromEntries(
  GUARDRAIL_OUTCOME_META.map((item) => [item.key, item])
) as Record<GuardrailOutcomeKey, GuardrailOutcomeMeta>;

export const GUARDRAIL_PHASE_OPTIONS = [
  { value: 'input', label: 'Input' },
  { value: 'input_parallel', label: 'Input (parallel)' },
  { value: 'output', label: 'Output' },
  { value: 'output_stream', label: 'Output (stream)' },
  { value: 'output_async', label: 'Output (async)' }
] as const;

export const GUARDRAIL_ACTION_OPTIONS = [
  { value: 'block', label: 'Block' },
  { value: 'redact', label: 'Redact' },
  { value: 'mask', label: 'Mask' },
  { value: 'annotate', label: 'Annotate' }
] as const;

export const GUARDRAIL_DIMENSION_ITEMS: readonly { value: GuardrailBreakdownDimension; label: string }[] = [
  { value: 'guardrail_id', label: 'Check' },
  { value: 'outcome', label: 'Outcome' },
  { value: 'phase', label: 'Phase' },
  { value: 'action', label: 'Action' },
  { value: 'category', label: 'Category' }
] as const;

export const RANGE_PRESET_HOURS: Record<Exclude<GuardrailAnalyticsRangePreset, 'custom'>, number> = {
  '24h': 24,
  '7d': 7 * 24,
  '30d': 30 * 24,
  '90d': 90 * 24
};

export interface GuardrailAnalyticsDraft {
  preset: GuardrailAnalyticsRangePreset;
  start: string;
  end: string;
  granularity: 'hour' | 'day';
  route: string;
  projectId: string;
  guardrailId: string;
  outcome: string;
  phase: string;
  action: string;
}

export function createDefaultAnalyticsDraft(
  preset: Exclude<GuardrailAnalyticsRangePreset, 'custom'> = '7d',
  now: Date = new Date()
): GuardrailAnalyticsDraft {
  const end = new Date(now.valueOf());
  const start = new Date(now.valueOf() - RANGE_PRESET_HOURS[preset] * 3600_000);
  return {
    preset,
    start: dateTimeLocalValue(start),
    end: dateTimeLocalValue(end),
    granularity: preset === '24h' ? 'hour' : 'day',
    route: '',
    projectId: '',
    guardrailId: '',
    outcome: '',
    phase: '',
    action: ''
  };
}

export function draftToAnalyticsFilters(draft: GuardrailAnalyticsDraft): {
  filters: GuardrailAnalyticsFilters | null;
  error: string | null;
} {
  const startDate = new Date(draft.start);
  const endDate = new Date(draft.end);
  if (Number.isNaN(startDate.valueOf()) || Number.isNaN(endDate.valueOf())) {
    return { filters: null, error: 'Enter valid start and end timestamps.' };
  }
  if (endDate <= startDate) {
    return { filters: null, error: 'End time must be later than start time.' };
  }
  const maxMs = 366 * 24 * 3600_000;
  if (endDate.valueOf() - startDate.valueOf() > maxMs) {
    return { filters: null, error: 'Time range cannot exceed 366 days.' };
  }

  return {
    error: null,
    filters: {
      start: startDate.toISOString(),
      end: endDate.toISOString(),
      route: draft.route.trim() || undefined,
      project_id: draft.projectId.trim() || undefined,
      guardrail_id: draft.guardrailId.trim() || undefined,
      outcome: (draft.outcome.trim() || undefined) as GuardrailAnalyticsFilters['outcome'],
      phase: (draft.phase.trim() || undefined) as GuardrailAnalyticsFilters['phase'],
      action: (draft.action.trim() || undefined) as GuardrailAnalyticsFilters['action']
    }
  };
}

export interface RequestExplorerDrilldown {
  start: string;
  end: string;
  route?: string;
  projectId?: string;
  guardrailId?: string;
  guardrailOutcome?: string;
}

export function buildRequestExplorerHref(target: RequestExplorerDrilldown): string {
  const params = new URLSearchParams();
  params.set('started_after', target.start);
  params.set('started_before', target.end);
  if (target.route) params.set('route', target.route);
  if (target.projectId) params.set('project_id', target.projectId);
  if (target.guardrailId) params.set('guardrail_id', target.guardrailId);
  if (target.guardrailOutcome) params.set('guardrail_outcome', target.guardrailOutcome);
  return resolve(`requests?${params.toString()}` as Path);
}
