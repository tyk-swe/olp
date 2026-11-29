import { captureResult, type Result } from '#lib/editing/result.js';
import { dateTimeLocalValue } from '#lib/format.js';
import type { PriceDraft, PricingRevision } from './pricing';
import type { CardPriceDraft } from './rateCards';
import {
  optionalDecimal,
  tierRows,
  toolFeeRows,
  windowsDraft
} from './pricingValidation';

// The row shapes the shared price-fields editor binds, and helpers mapping
// them to the price-entry fields pricing revisions and rate cards share.
export type ToolFeeRow = { name: string; fee: string };
export type ContainerFeeRow = { tier: string; fee: string };
export type TierRow = { threshold: string; rates: Record<string, string> };
export type WindowPeriodRow = {
  days: number[];
  start: string;
  end: string;
  multiplier: string;
};

export type PriceFieldValues = {
  inputPrice: string;
  cachedInputPrice: string;
  cacheWritePrice: string;
  cacheWrite5mPrice: string;
  cacheWrite1hPrice: string;
  outputPrice: string;
  unitPrice: string;
  audioInputPrice: string;
  cachedAudioInputPrice: string;
  audioOutputPrice: string;
  imageInputPrice: string;
  cachedImageInputPrice: string;
  imageOutputPrice: string;
  perRequestPrice: string;
  trainingPrice: string;
  storagePrice: string;
  cacheStoragePrice: string;
  containerFees: ContainerFeeRow[];
  batchMultiplier: string;
  toolFees: ToolFeeRow[];
  tiers: TierRow[];
  windowZone: string;
  windowPeriods: WindowPeriodRow[];
};

type PriceTextField = {
  [Key in keyof PriceFieldValues]: PriceFieldValues[Key] extends string
    ? Key
    : never;
}[keyof PriceFieldValues];

export const priceInputs: readonly {
  readonly key: PriceTextField;
  readonly id: string;
  readonly label: string;
  readonly placeholder: string;
  readonly help?: string;
}[] = [
  {
    key: 'inputPrice',
    id: 'input-price',
    label: 'Input / million',
    placeholder: '2.50'
  },
  {
    key: 'cachedInputPrice',
    id: 'cached-input-price',
    label: 'Cached input / million',
    placeholder: '0.25',
    help: 'Leave empty to bill cached tokens at the full input rate.'
  },
  {
    key: 'cacheWritePrice',
    id: 'cache-write-price',
    label: 'Cache write / million',
    placeholder: '3.00',
    help: 'Leave empty to bill cache writes at the full input rate.'
  },
  {
    key: 'cacheWrite5mPrice',
    id: 'cache-write-5m-price',
    label: 'Cache write 5m / million',
    placeholder: '3.00',
    help: 'Defaults to the cache write rate, then input.'
  },
  {
    key: 'cacheWrite1hPrice',
    id: 'cache-write-1h-price',
    label: 'Cache write 1h / million',
    placeholder: '6.00',
    help: 'Defaults to the cache write rate, then input.'
  },
  {
    key: 'outputPrice',
    id: 'output-price',
    label: 'Output / million',
    placeholder: '10.00'
  },
  {
    key: 'unitPrice',
    id: 'unit-price',
    label: 'Media unit price',
    placeholder: '0.04'
  },
  {
    key: 'audioInputPrice',
    id: 'audio-input-price',
    label: 'Audio input / million',
    placeholder: '4.00'
  },
  {
    key: 'cachedAudioInputPrice',
    id: 'cached-audio-input-price',
    label: 'Cached audio input / million',
    placeholder: '0.50',
    help: 'Defaults to cached input, then input.'
  },
  {
    key: 'audioOutputPrice',
    id: 'audio-output-price',
    label: 'Audio output / million',
    placeholder: '16.00',
    help: 'Defaults to the output rate.'
  },
  {
    key: 'imageInputPrice',
    id: 'image-input-price',
    label: 'Image input / million',
    placeholder: '6.00',
    help: 'Defaults to the input rate.'
  },
  {
    key: 'cachedImageInputPrice',
    id: 'cached-image-input-price',
    label: 'Cached image input / million',
    placeholder: '0.75',
    help: 'Defaults to cached input, then input.'
  },
  {
    key: 'imageOutputPrice',
    id: 'image-output-price',
    label: 'Image output / million',
    placeholder: '24.00',
    help: 'Defaults to the output rate.'
  },
  {
    key: 'perRequestPrice',
    id: 'per-request-price',
    label: 'Per-request fee',
    placeholder: '0.01',
    help: 'Charged once per successful attempt.'
  },
  {
    key: 'trainingPrice',
    id: 'training-price',
    label: 'Training / million tokens',
    placeholder: '8.00'
  },
  {
    key: 'storagePrice',
    id: 'storage-price',
    label: 'Storage / GiB-day',
    placeholder: '0.10',
    help: 'One GiB is 1,073,741,824 bytes.'
  },
  {
    key: 'cacheStoragePrice',
    id: 'cache-storage-price',
    label: 'Cache storage / million token-hours',
    placeholder: '1.00'
  },
  {
    key: 'batchMultiplier',
    id: 'batch-multiplier',
    label: 'Batch multiplier',
    placeholder: '0.50',
    help: 'Applies to usage marked batch; batch usage without a multiplier is unpriced.'
  }
];

export function emptyPriceFields(): PriceFieldValues {
  return {
    inputPrice: '',
    cachedInputPrice: '',
    cacheWritePrice: '',
    cacheWrite5mPrice: '',
    cacheWrite1hPrice: '',
    outputPrice: '',
    unitPrice: '',
    audioInputPrice: '',
    cachedAudioInputPrice: '',
    audioOutputPrice: '',
    imageInputPrice: '',
    cachedImageInputPrice: '',
    imageOutputPrice: '',
    perRequestPrice: '',
    trainingPrice: '',
    storagePrice: '',
    cacheStoragePrice: '',
    containerFees: [],
    batchMultiplier: '',
    toolFees: [],
    tiers: [],
    windowZone: '',
    windowPeriods: []
  };
}

// The per-million rate fields an entry names, in declaration order; tier
// rows name exactly these.
export function rateFieldPairs(values: {
  inputPrice: string;
  cachedInputPrice: string;
  cacheWritePrice: string;
  cacheWrite5mPrice: string;
  cacheWrite1hPrice: string;
  outputPrice: string;
  audioInputPrice: string;
  cachedAudioInputPrice: string;
  audioOutputPrice: string;
  imageInputPrice: string;
  cachedImageInputPrice: string;
  imageOutputPrice: string;
}): readonly (readonly [string, string])[] {
  return [
    ['input_per_million', values.inputPrice],
    ['cached_input_per_million', values.cachedInputPrice],
    ['cache_write_input_per_million', values.cacheWritePrice],
    ['cache_write_5m_input_per_million', values.cacheWrite5mPrice],
    ['cache_write_1h_input_per_million', values.cacheWrite1hPrice],
    ['output_per_million', values.outputPrice],
    ['audio_input_per_million', values.audioInputPrice],
    ['cached_audio_input_per_million', values.cachedAudioInputPrice],
    ['audio_output_per_million', values.audioOutputPrice],
    ['image_input_per_million', values.imageInputPrice],
    ['cached_image_input_per_million', values.cachedImageInputPrice],
    ['image_output_per_million', values.imageOutputPrice]
  ] as const;
}

export function priceEntryFields(values: PriceFieldValues) {
  return {
    input_per_million: optionalDecimal(values.inputPrice),
    cached_input_per_million: optionalDecimal(values.cachedInputPrice),
    cache_write_input_per_million: optionalDecimal(values.cacheWritePrice),
    cache_write_5m_input_per_million: optionalDecimal(values.cacheWrite5mPrice),
    cache_write_1h_input_per_million: optionalDecimal(values.cacheWrite1hPrice),
    output_per_million: optionalDecimal(values.outputPrice),
    unit_price: optionalDecimal(values.unitPrice),
    audio_input_per_million: optionalDecimal(values.audioInputPrice),
    cached_audio_input_per_million: optionalDecimal(
      values.cachedAudioInputPrice
    ),
    audio_output_per_million: optionalDecimal(values.audioOutputPrice),
    image_input_per_million: optionalDecimal(values.imageInputPrice),
    cached_image_input_per_million: optionalDecimal(
      values.cachedImageInputPrice
    ),
    image_output_per_million: optionalDecimal(values.imageOutputPrice),
    per_request: optionalDecimal(values.perRequestPrice),
    training_per_million: optionalDecimal(values.trainingPrice),
    storage_per_gib_day: optionalDecimal(values.storagePrice),
    cache_storage_per_million_token_hour: optionalDecimal(
      values.cacheStoragePrice
    ),
    container_per_session: containerFeeRows(values.containerFees),
    batch_multiplier: optionalDecimal(values.batchMultiplier),
    tool_calls: toolFeeRows(values.toolFees),
    tiers: tierRows(
      values.tiers,
      rateFieldPairs(values)
        .filter(([, value]) => optionalDecimal(value) != null)
        .map(([key]) => key)
    ),
    windows: windowsDraft(values.windowZone, values.windowPeriods)
  };
}

// Memory tiers are native billing keys. Keep decimal fees as source strings;
// converting them to numbers would lose precision before server settlement.
export function containerFeeRows(
  rows: ContainerFeeRow[]
): Record<string, string> | null {
  const fees: Record<string, string> = {};
  for (const row of rows) {
    const tier = row.tier.trim();
    if (!tier && !row.fee.trim()) continue;
    if (!/^[1-9][0-9]{0,4}g$/.test(tier))
      throw new Error('Enter a container memory tier such as 1g, 4g or 16g.');
    if (Object.hasOwn(fees, tier))
      throw new Error(`Container tier ${tier} is listed twice.`);
    const fee = optionalDecimal(row.fee);
    if (fee === null)
      throw new Error(`Enter a session fee for container tier ${tier}.`);
    fees[tier] = fee;
  }
  if (Object.keys(fees).length > 16)
    throw new Error('At most 16 container memory tiers per price.');
  return Object.keys(fees).length ? fees : null;
}

export type PricingRevisionFormValues = PriceFieldValues & {
  providerKind: string | null;
  vendorId: string;
  providerId: string;
  model: string;
  operation: string;
  currency: string;
  effectiveAt: string;
};

export function priceRevisionDraft(
  values: PricingRevisionFormValues
): PriceDraft {
  return {
    provider_kind: values.providerKind as PriceDraft['provider_kind'],
    vendor_id: values.vendorId || null,
    provider_id: values.providerId || null,
    model: values.model.trim(),
    operation: values.operation as PriceDraft['operation'],
    ...priceEntryFields(values),
    currency: values.currency.trim().toUpperCase()
  };
}

export function hasAnyPrice(price: PriceDraft): boolean {
  return Boolean(
    price.input_per_million ||
    price.output_per_million ||
    price.unit_price ||
    price.per_request ||
    price.training_per_million ||
    price.storage_per_gib_day ||
    price.cache_storage_per_million_token_hour ||
    price.container_per_session ||
    price.audio_input_per_million ||
    price.audio_output_per_million ||
    price.image_input_per_million ||
    price.image_output_per_million ||
    price.tool_calls
  );
}

export function preparePricingRevision(
  values: PricingRevisionFormValues
): Result<{ effectiveAt: string; prices: PriceDraft[] }> {
  if (!values.providerKind || !values.model.trim() || !values.operation.trim())
    return {
      ok: false,
      error: new Error('Provider kind, model, and operation are required.')
    };
  return captureResult(() => {
    const price = priceRevisionDraft(values);
    if (!hasAnyPrice(price)) throw new Error('Enter at least one price.');
    return {
      effectiveAt: new Date(values.effectiveAt).toISOString(),
      prices: [price]
    };
  });
}

const CLEARED_EVEN_IF_EDITED: ReadonlySet<string> = new Set([
  'containerFees',
  'toolFees',
  'tiers',
  'windowZone',
  'windowPeriods'
]);

export function pricingFormResets(
  current: PricingRevisionFormValues,
  submitted: PricingRevisionFormValues,
  now: Date
): Partial<PricingRevisionFormValues> {
  const blank: Partial<PricingRevisionFormValues> = {
    ...emptyPriceFields(),
    model: '',
    providerId: '',
    effectiveAt: dateTimeLocalValue(now)
  };
  return Object.fromEntries(
    Object.entries(blank).filter(([key]) => {
      const field = key as keyof PricingRevisionFormValues;
      return (
        CLEARED_EVEN_IF_EDITED.has(field) || current[field] === submitted[field]
      );
    })
  );
}

// One compact line for the components beyond the per-million table columns.
export function extraComponents(
  price: PricingRevision['prices'][number]
): string {
  const parts: string[] = [];
  for (const [key, label] of [
    ['audio_input_per_million', 'audio in'],
    ['cached_audio_input_per_million', 'cached audio'],
    ['audio_output_per_million', 'audio out'],
    ['image_input_per_million', 'image in'],
    ['cached_image_input_per_million', 'cached image'],
    ['image_output_per_million', 'image out'],
    ['training_per_million', 'training / million'],
    ['storage_per_gib_day', 'storage / GiB-day'],
    [
      'cache_storage_per_million_token_hour',
      'cache storage / million token-hours'
    ],
    ['per_request', 'per request'],
    ['batch_multiplier', 'batch']
  ] as const) {
    if ((price as Record<string, unknown>)[key] != null)
      parts.push(`${label} ${(price as Record<string, unknown>)[key]}`);
  }
  if (price.tool_calls && Object.keys(price.tool_calls).length)
    parts.push(`tools ${Object.keys(price.tool_calls).join(', ')}`);
  if (price.container_per_session)
    for (const [tier, fee] of Object.entries(price.container_per_session))
      parts.push(`container ${tier} / session ${fee}`);
  if (price.tiers?.length) parts.push(`${price.tiers.length} tiers`);
  if (price.windows?.time_zone)
    parts.push(`windows ${price.windows.time_zone}`);
  return parts.join(' · ');
}

export type PriceEntryRow = PriceFieldValues & {
  providerKind: string;
  vendorId: string;
  model: string;
  operation: string;
};

export function emptyPriceRow(providerKind: string): PriceEntryRow {
  return {
    providerKind,
    vendorId: '',
    model: '',
    operation: 'generation',
    ...emptyPriceFields()
  };
}

function cardPriceDraft(row: PriceEntryRow): CardPriceDraft | null {
  if (!row.providerKind || !row.model.trim()) return null;
  return {
    provider_kind: row.providerKind as CardPriceDraft['provider_kind'],
    vendor_id: row.vendorId || null,
    model: row.model.trim(),
    operation: row.operation as CardPriceDraft['operation'],
    ...priceEntryFields(row)
  };
}

export function prepareRateCardRevision(
  markup: string,
  effectiveAt: string,
  rows: readonly PriceEntryRow[]
) {
  return captureResult(() => {
    const prices = rows.map(cardPriceDraft).filter((price) => price !== null);
    return {
      effective_at: effectiveAt
        ? new Date(effectiveAt).toISOString()
        : undefined,
      markup: markup.trim(),
      prices: prices.length ? prices : undefined
    };
  });
}
