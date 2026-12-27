import { required, validated, wholeNumber, type FieldErrors, type Validation } from '#lib/editing/validation.js';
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

export type CalculatorField =
  'providerId' | 'model' | 'startedAt' | TokenKey | `toolCalls.${number}.count` | 'tokenShares';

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

export function quoteRequest(form: CalculatorForm): Validation<PricingQuoteRequest, CalculatorField> {
  const fieldErrors: Partial<Record<CalculatorField, string>> = {};
  const model = form.model.trim();
  const providerError = required(form.providerId, 'Choose a provider.');
  if (providerError) fieldErrors.providerId = providerError;
  const modelError = required(model, 'Enter a model name.');
  if (modelError) fieldErrors.model = modelError;

  let hasTokenError = false;
  for (const [key, label] of tokenFields) {
    const value = form.tokens[key]?.trim();
    const error = value && wholeNumber(value, {}, `${label} must be a non-negative whole number.`);
    if (error) {
      fieldErrors[key] = error;
      hasTokenError = true;
    }
  }

  for (let index = 0; index < form.toolCalls.length; index += 1) {
    const { name, count } = form.toolCalls[index];
    if (!name.trim() || !count.trim()) continue;
    const error = wholeNumber(count, { min: 1 }, 'Tool calls must be a positive whole number.');
    if (error) fieldErrors[`toolCalls.${index}.count`] = error;
  }

  const counts = tokenCounts(form.tokens);
  if (!hasTokenError && !sharesFit(counts)) {
    fieldErrors.tokenShares = 'Token shares must fit inside the input and output totals.';
  }

  const mediaUnits = form.mediaUnits.trim();
  const startedAtRaw = form.startedAt.trim();
  let startedAt: string | undefined;
  if (startedAtRaw) {
    const parsed = new Date(startedAtRaw);
    if (Number.isNaN(parsed.valueOf())) {
      fieldErrors.startedAt = 'Started at must be a valid date and time.';
    } else {
      startedAt = parsed.toISOString();
    }
  }

  return validated<PricingQuoteRequest, CalculatorField>(fieldErrors as FieldErrors<CalculatorField>, () => ({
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
  }));
}
