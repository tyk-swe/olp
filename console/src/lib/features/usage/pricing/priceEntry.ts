import { formProblem, type Validation } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import { optionalDecimal, tierRows, toolFeeRows, windowsDraft } from './pricingValidation.js';

export type ToolFeeRow = { name: string; fee: string };
export type ContainerFeeRow = { tier: string; fee: string };
export type TierRow = { threshold: string; rates: Record<string, string> };
export type WindowPeriodRow = { days: number[]; start: string; end: string; multiplier: string };

const priceFields = [
  {
    input: { key: 'inputPrice', id: 'input-price', label: 'Input / million', placeholder: '2.50' },
    decimal: 'input_per_million',
    rate: true
  },
  {
    input: {
      key: 'cachedInputPrice',
      id: 'cached-input-price',
      label: 'Cached input / million',
      placeholder: '0.25',
      help: 'Leave empty to bill cached tokens at the full input rate.'
    },
    decimal: 'cached_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'cacheWritePrice',
      id: 'cache-write-price',
      label: 'Cache write / million',
      placeholder: '3.00',
      help: 'Leave empty to bill cache writes at the full input rate.'
    },
    decimal: 'cache_write_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'cacheWrite5mPrice',
      id: 'cache-write-5m-price',
      label: 'Cache write 5m / million',
      placeholder: '3.00',
      help: 'Defaults to the cache write rate, then input.'
    },
    decimal: 'cache_write_5m_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'cacheWrite1hPrice',
      id: 'cache-write-1h-price',
      label: 'Cache write 1h / million',
      placeholder: '6.00',
      help: 'Defaults to the cache write rate, then input.'
    },
    decimal: 'cache_write_1h_input_per_million',
    rate: true
  },
  {
    input: { key: 'outputPrice', id: 'output-price', label: 'Output / million', placeholder: '10.00' },
    decimal: 'output_per_million',
    rate: true
  },
  {
    input: { key: 'unitPrice', id: 'unit-price', label: 'Media unit price', placeholder: '0.04' },
    decimal: 'unit_price',
    rate: false
  },
  {
    input: { key: 'audioInputPrice', id: 'audio-input-price', label: 'Audio input / million', placeholder: '4.00' },
    decimal: 'audio_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'cachedAudioInputPrice',
      id: 'cached-audio-input-price',
      label: 'Cached audio input / million',
      placeholder: '0.50',
      help: 'Defaults to cached input, then input.'
    },
    decimal: 'cached_audio_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'audioOutputPrice',
      id: 'audio-output-price',
      label: 'Audio output / million',
      placeholder: '16.00',
      help: 'Defaults to the output rate.'
    },
    decimal: 'audio_output_per_million',
    rate: true
  },
  {
    input: {
      key: 'imageInputPrice',
      id: 'image-input-price',
      label: 'Image input / million',
      placeholder: '6.00',
      help: 'Defaults to the input rate.'
    },
    decimal: 'image_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'cachedImageInputPrice',
      id: 'cached-image-input-price',
      label: 'Cached image input / million',
      placeholder: '0.75',
      help: 'Defaults to cached input, then input.'
    },
    decimal: 'cached_image_input_per_million',
    rate: true
  },
  {
    input: {
      key: 'imageOutputPrice',
      id: 'image-output-price',
      label: 'Image output / million',
      placeholder: '24.00',
      help: 'Defaults to the output rate.'
    },
    decimal: 'image_output_per_million',
    rate: true
  },
  {
    input: {
      key: 'perRequestPrice',
      id: 'per-request-price',
      label: 'Per-request fee',
      placeholder: '0.01',
      help: 'Charged once per successful attempt.'
    },
    decimal: 'per_request',
    rate: false
  },
  {
    input: { key: 'trainingPrice', id: 'training-price', label: 'Training / million tokens', placeholder: '8.00' },
    decimal: 'training_per_million',
    rate: false
  },
  {
    input: {
      key: 'storagePrice',
      id: 'storage-price',
      label: 'Storage / GiB-day',
      placeholder: '0.10',
      help: 'One GiB is 1,073,741,824 bytes.'
    },
    decimal: 'storage_per_gib_day',
    rate: false
  },
  {
    input: {
      key: 'cacheStoragePrice',
      id: 'cache-storage-price',
      label: 'Cache storage / million token-hours',
      placeholder: '1.00'
    },
    decimal: 'cache_storage_per_million_token_hour',
    rate: false
  },
  {
    input: {
      key: 'batchMultiplier',
      id: 'batch-multiplier',
      label: 'Batch multiplier',
      placeholder: '0.50',
      help: 'Applies to usage marked batch; batch usage without a multiplier is unpriced.'
    },
    decimal: 'batch_multiplier',
    rate: false
  }
] as const;

type PriceTextField = (typeof priceFields)[number]['input']['key'];
type DecimalFieldName = (typeof priceFields)[number]['decimal'];
type RateTextField = Extract<(typeof priceFields)[number], { rate: true }>['input']['key'];

export type PriceFieldValues = Record<PriceTextField, string> & {
  containerFees: ContainerFeeRow[];
  toolFees: ToolFeeRow[];
  tiers: TierRow[];
  windowZone: string;
  windowPeriods: WindowPeriodRow[];
};

type PriceInput = {
  readonly key: PriceTextField;
  readonly id: string;
  readonly label: string;
  readonly placeholder: string;
  readonly help?: string;
};

export const priceInputs: readonly PriceInput[] = priceFields.map(({ input }) => ({ ...input }));

export function emptyPriceFields(): PriceFieldValues {
  return {
    ...(Object.fromEntries(priceFields.map(({ input }) => [input.key, ''])) as Record<PriceTextField, string>),
    containerFees: [],
    toolFees: [],
    tiers: [],
    windowZone: '',
    windowPeriods: []
  };
}

export function rateFieldPairs(values: Pick<PriceFieldValues, RateTextField>): readonly (readonly [string, string])[] {
  return priceFields.flatMap((field) =>
    field.rate ? [[field.decimal, values[field.input.key as RateTextField]] as const] : []
  );
}

type PriceEntryPayload = Record<DecimalFieldName, string | null> & {
  container_per_session: Record<string, string> | null;
  tool_calls: Record<string, string> | null;
  tiers: components['schemas']['PriceTier'][] | null;
  windows: components['schemas']['PriceWindows'] | null;
};

export function priceEntryFields(values: PriceFieldValues): Validation<PriceEntryPayload, never> {
  const decimals: Partial<Record<DecimalFieldName, string | null>> = {};
  for (const { input, decimal: apiKey } of priceFields) {
    const parsed = optionalDecimal(values[input.key]);
    if (!parsed.ok) return parsed;
    decimals[apiKey] = parsed.value;
  }
  const containerFees = containerFeeRows(values.containerFees);
  if (!containerFees.ok) return containerFees;
  const toolCalls = toolFeeRows(values.toolFees);
  if (!toolCalls.ok) return toolCalls;
  const filledRates = rateFieldPairs(values)
    .filter(([key]) => decimals[key as DecimalFieldName] != null)
    .map(([key]) => key);
  const tiers = tierRows(values.tiers, filledRates);
  if (!tiers.ok) return tiers;
  const windows = windowsDraft(values.windowZone, values.windowPeriods);
  if (!windows.ok) return windows;
  return {
    ok: true,
    value: {
      ...(decimals as Record<DecimalFieldName, string | null>),
      container_per_session: containerFees.value,
      tool_calls: toolCalls.value,
      tiers: tiers.value,
      windows: windows.value
    }
  };
}

// Keep decimal fees as source strings; numbers lose precision before server settlement.
export function containerFeeRows(rows: ContainerFeeRow[]): Validation<Record<string, string> | null, never> {
  const fees: Record<string, string> = {};
  for (const row of rows) {
    const tier = row.tier.trim();
    if (!tier && !row.fee.trim()) continue;
    if (!/^[1-9][0-9]{0,4}g$/.test(tier)) return formProblem('Enter a container memory tier such as 1g, 4g or 16g.');
    if (Object.hasOwn(fees, tier)) return formProblem(`Container tier ${tier} is listed twice.`);
    const fee = optionalDecimal(row.fee);
    if (!fee.ok) return fee;
    if (fee.value === null) return formProblem(`Enter a session fee for container tier ${tier}.`);
    fees[tier] = fee.value;
  }
  const count = Object.keys(fees).length;
  if (count > 16) return formProblem('At most 16 container memory tiers per price.');
  return { ok: true, value: count ? fees : null };
}
