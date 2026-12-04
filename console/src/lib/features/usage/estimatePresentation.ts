import { formatInteger, formatSignedPercent } from '#lib/format.js';

export type EstimateTotals = {
  estimated_input_tokens: string;
  reported_input_tokens: string;
  estimated_attempt_count: number;
};

export type EstimatePresentation = {
  error: string;
  note: string;
  comparison: string;
  sample: string;
  hasSample: boolean;
};

export function estimationError(totals: EstimateTotals): number | null {
  const estimated = Number(totals.estimated_input_tokens);
  const reported = Number(totals.reported_input_tokens);
  if (
    totals.estimated_attempt_count <= 0 ||
    !Number.isFinite(estimated) ||
    !Number.isFinite(reported) ||
    reported <= 0
  )
    return null;
  return (estimated - reported) / reported;
}

export function presentEstimate(totals: EstimateTotals): EstimatePresentation {
  const ratio = estimationError(totals);
  const error = formatSignedPercent(ratio);
  const attempts = totals.estimated_attempt_count;
  if (attempts <= 0)
    return {
      error,
      note: 'No attempt had both an estimate and reported input usage.',
      comparison: '—',
      sample: 'No attempts',
      hasSample: false
    };
  const sample = `${formatInteger(attempts)} ${attempts === 1 ? 'attempt' : 'attempts'}`;
  const comparison = `${formatInteger(totals.estimated_input_tokens)} / ${formatInteger(totals.reported_input_tokens)}`;
  if (ratio === null)
    return {
      error,
      note: 'The providers reported no input tokens for these attempts.',
      comparison,
      sample,
      hasSample: true
    };
  // The formatter signs only a ratio that survives rounding, so the sign is
  // the verdict and a bare figure is a match.
  const note = error.startsWith('+')
    ? 'Admission over-estimated input.'
    : error.startsWith('-')
      ? 'Admission under-estimated input.'
      : 'Estimates matched reported input.';
  return { error, note, comparison, sample, hasSample: true };
}
