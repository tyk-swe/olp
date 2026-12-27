import { formProblem, wholeNumber, type Validation } from '#lib/editing/validation.js';
import type { PricingQuoteRequest } from './quote.js';

export const primaryTokenFields = [
  ['input_tokens', 'Input tokens'],
  ['output_tokens', 'Output tokens'],
  ['cached_input_tokens', 'Cached input tokens']
] as const;

export const additionalTokenFields = [
  ['cache_write_input_tokens', 'Cache write tokens'],
  ['cache_write_5m_input_tokens', '5-minute cache writes'],
  ['cache_write_1h_input_tokens', '1-hour cache writes'],
  ['audio_input_tokens', 'Audio input tokens'],
  ['cached_audio_input_tokens', 'Cached audio input tokens'],
  ['audio_output_tokens', 'Audio output tokens'],
  ['image_input_tokens', 'Image input tokens'],
  ['cached_image_input_tokens', 'Cached image input tokens'],
  ['image_output_tokens', 'Image output tokens']
] as const;

type TokenKey = (typeof primaryTokenFields | typeof additionalTokenFields)[number][0];

export type CalculatorForm = {
  providerId: string;
  model: string;
  operation: string;
  tokens: Partial<Record<TokenKey, string>>;
  toolCalls: { name: string; count: string }[];
  mediaUnits: string;
  startedAt: string;
  projectId: string;
  batch: boolean;
  successful: boolean;
};

export function emptyCalculatorForm(): CalculatorForm {
  return {
    providerId: '',
    model: '',
    operation: 'generation',
    tokens: {},
    toolCalls: [],
    mediaUnits: '',
    startedAt: '',
    projectId: '',
    batch: false,
    successful: true
  };
}

const tokenFields = [...primaryTokenFields, ...additionalTokenFields];

function tokenCounts(tokens: CalculatorForm['tokens']): Partial<Record<TokenKey, number>> {
  return Object.fromEntries(
    tokenFields.flatMap(([key]) => {
      const raw = tokens[key]?.trim();
      return raw ? [[key, Number(raw)]] : [];
    })
  );
}

function sharesFit(counts: Partial<Record<TokenKey, number>>): boolean {
  const total = (key: TokenKey) => counts[key] ?? 0;
  const cached = total('cached_input_tokens');
  const cachedAudio = total('cached_audio_input_tokens');
  const cachedImage = total('cached_image_input_tokens');
  const audio = total('audio_input_tokens');
  const image = total('image_input_tokens');
  const writes = total('cache_write_input_tokens');
  const inputs = cached + writes + audio - cachedAudio + image - cachedImage;
  const outputs = total('audio_output_tokens') + total('image_output_tokens');
  return !(
    inputs > total('input_tokens') ||
    outputs > total('output_tokens') ||
    cachedAudio > audio ||
    cachedImage > image ||
    cachedAudio + cachedImage > cached ||
    total('cache_write_5m_input_tokens') + total('cache_write_1h_input_tokens') > writes
  );
}

function toolCallCounts(rows: CalculatorForm['toolCalls']): Pick<PricingQuoteRequest['usage'], 'tool_calls'> {
  const named = Map.groupBy(
    rows.filter((row) => row.name.trim()),
    (row) => row.name.trim()
  );
  if (!named.size) return {};
  return {
    tool_calls: Object.fromEntries(
      Array.from(named, ([name, calls]) => [name, calls.reduce((sum, row) => sum + Number(row.count.trim() || '1'), 0)])
    )
  };
}

export function quoteRequest(form: CalculatorForm): Validation<PricingQuoteRequest, never> {
  const model = form.model.trim();
  if (!form.providerId || !model) return formProblem('Choose a provider and name the model.');
  for (const [key, label] of tokenFields) {
    const value = form.tokens[key]?.trim();
    const error = value && wholeNumber(value, {}, `${label} must be a non-negative whole number.`);
    if (error) return formProblem(error);
  }
  for (const { name, count } of form.toolCalls) {
    if (!name.trim() || !count.trim()) continue;
    const error = wholeNumber(count, { min: 1 }, 'Tool calls must be a positive whole number.');
    if (error) return formProblem(error);
  }
  const counts = tokenCounts(form.tokens);
  if (!sharesFit(counts)) return formProblem('Token shares must fit inside the input and output totals.');
  const mediaUnits = form.mediaUnits.trim();
  const startedAtRaw = form.startedAt.trim();
  let startedAt: string | undefined;
  if (startedAtRaw) {
    const parsed = new Date(startedAtRaw);
    if (Number.isNaN(parsed.valueOf())) return formProblem('Started at must be a valid date and time.');
    startedAt = parsed.toISOString();
  }
  return {
    ok: true,
    value: {
      provider_id: form.providerId,
      model,
      operation: form.operation,
      usage: {
        ...counts,
        ...toolCallCounts(form.toolCalls),
        ...(mediaUnits ? { media_units: mediaUnits } : {}),
        ...(form.batch ? { batch: true } : {})
      },
      started_at: startedAt,
      successful: form.successful,
      project_id: form.projectId || null
    }
  };
}
