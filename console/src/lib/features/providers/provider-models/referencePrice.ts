import type { components } from '#lib/management/schema.js';

export type ModelReferencePrice = components['schemas']['ModelReferencePrice'];

export type FormattedReferencePrice = { summary: string; cached: string | null; listed: boolean };

const LOCALE = 'en-US';
const rateFormats = new Map<string, Intl.NumberFormat>();

function rateFormat(currency: string): Intl.NumberFormat {
  const existing = rateFormats.get(currency);
  if (existing) return existing;
  const format = new Intl.NumberFormat(LOCALE, {
    style: 'currency',
    currency,
    minimumFractionDigits: 2,
    maximumFractionDigits: 6
  });
  rateFormats.set(currency, format);
  return format;
}

export function formatReferenceRate(value: string | null | undefined, currency: string): string {
  if (value === null || value === undefined || value === '') return '—';
  const numeric = Number(value);
  if (!Number.isFinite(numeric)) return `${value} ${currency}`;
  return rateFormat(currency).format(numeric);
}

export function formatReferencePrice(price: ModelReferencePrice | null | undefined): FormattedReferencePrice {
  if (!price || (price.input_per_million == null && price.output_per_million == null)) {
    return { summary: 'Unlisted', cached: null, listed: false };
  }
  const input = formatReferenceRate(price.input_per_million, price.currency);
  const output = formatReferenceRate(price.output_per_million, price.currency);
  const cached =
    price.cached_input_per_million != null
      ? `Cached ${formatReferenceRate(price.cached_input_per_million, price.currency)}`
      : null;
  return { summary: `${input} / ${output}`, cached, listed: true };
}
