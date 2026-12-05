import { validated, type Validation } from '#lib/editing/validation.js';
import type {
  InvestigationEvidence,
  InvestigationWrite
} from './investigationApi';

export type InvestigationField =
  'projectId' | 'from' | 'to' | 'minDuration' | 'maxDuration' | 'summary';

export type InvestigationDraft = {
  readonly projectId: string;
  readonly validProject: boolean;
  readonly from: string;
  readonly to: string;
  readonly runId: string;
  readonly tool: string;
  readonly minDuration: string;
  readonly maxDuration: string;
  readonly errorFilter: string;
  readonly summary: string;
  readonly evidence: readonly InvestigationEvidence[];
};

export const investigationServerFields: Readonly<
  Record<string, InvestigationField>
> = {
  project_id: 'projectId',
  filters: 'from',
  summary: 'summary'
};

function parseDateFilter(value: string, label: string) {
  const trimmed = value.trim();
  if (!trimmed) return { date: undefined, error: undefined };
  const date = new Date(trimmed);
  if (Number.isNaN(date.valueOf()))
    return { date: undefined, error: `Enter a valid ${label} time.` };
  return { date, error: undefined };
}

function parseDurationFilter(value: string, label: string) {
  const trimmed = value.trim();
  if (!trimmed) return { value: undefined, error: undefined };
  if (!/^\d+$/.test(trimmed))
    return {
      value: undefined,
      error: `${label} must be a whole number of milliseconds.`
    };
  const parsed = Number(trimmed);
  if (!Number.isSafeInteger(parsed))
    return { value: undefined, error: `${label} is too large.` };
  return { value: parsed, error: undefined };
}

export function validateInvestigationDraft(
  draft: InvestigationDraft
): Validation<InvestigationWrite, InvestigationField> {
  const from = parseDateFilter(draft.from, 'start');
  const to = parseDateFilter(draft.to, 'end');
  const rangeError =
    !to.error && from.date && to.date && from.date > to.date
      ? 'Enter an end time on or after the start time.'
      : undefined;
  const min = parseDurationFilter(draft.minDuration, 'Minimum duration');
  const max = parseDurationFilter(draft.maxDuration, 'Maximum duration');
  const durationRangeError =
    !max.error &&
    min.value !== undefined &&
    max.value !== undefined &&
    min.value > max.value
      ? 'Maximum duration must be at least the minimum duration.'
      : undefined;
  const summary = draft.summary.trim();
  const summaryError = !summary
    ? 'Enter a summary.'
    : [...summary].length > 4096
      ? 'Summary must be at most 4096 characters.'
      : undefined;
  const runId = draft.runId.trim();
  const tool = draft.tool.trim();

  return validated(
    {
      projectId: !draft.validProject ? 'Choose a project.' : undefined,
      from: from.error,
      to: to.error ?? rangeError,
      minDuration: min.error,
      maxDuration: max.error ?? durationRangeError,
      summary: summaryError
    },
    () => ({
      project_id: draft.projectId,
      filters: {
        ...(from.date ? { from: from.date.toISOString() } : {}),
        ...(to.date ? { to: to.date.toISOString() } : {}),
        ...(runId ? { run_id: runId } : {}),
        ...(min.value !== undefined ? { min_duration_ms: min.value } : {}),
        ...(max.value !== undefined ? { max_duration_ms: max.value } : {}),
        ...(draft.errorFilter ? { error: draft.errorFilter === 'true' } : {}),
        ...(tool ? { tool } : {})
      },
      evidence: [...draft.evidence],
      summary
    })
  );
}
