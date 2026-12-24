import { isJsonObject, parseJsonArray } from '#lib/editing/json.js';

export type PricingOverrideRow = {
  provider_kind: string;
  model: string;
  operation: string;
  currency: string;
  input_per_million: string;
  output_per_million: string;
  unit_price: string;
  extra: Record<string, unknown>;
};

const KNOWN_KEYS = new Set([
  'provider_kind',
  'model',
  'operation',
  'currency',
  'input_per_million',
  'output_per_million',
  'unit_price'
]);

export const PRICING_OVERRIDES_TEMPLATE = JSON.stringify(
  [
    {
      provider_kind: 'openai',
      model: 'gpt-4o',
      operation: 'generation',
      currency: 'USD',
      input_per_million: '2.50',
      output_per_million: '10.00'
    }
  ],
  null,
  2
);

export function emptyPricingOverrideRow(): PricingOverrideRow {
  return {
    provider_kind: 'openai',
    model: '',
    operation: 'generation',
    currency: 'USD',
    input_per_million: '',
    output_per_million: '',
    unit_price: '',
    extra: {}
  };
}

export function readPricingOverrides(jsonText: string): PricingOverrideRow[] | null {
  if (!jsonText.trim()) return [];
  const arr = parseJsonArray(jsonText);
  if (!arr) return null;
  const rows: PricingOverrideRow[] = [];
  for (const item of arr) {
    if (!isJsonObject(item)) return null;
    const extra: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(item)) {
      if (!KNOWN_KEYS.has(k)) extra[k] = v;
    }
    rows.push({
      provider_kind: typeof item.provider_kind === 'string' ? item.provider_kind : '',
      model: typeof item.model === 'string' ? item.model : '',
      operation: typeof item.operation === 'string' ? item.operation : 'generation',
      currency: typeof item.currency === 'string' ? item.currency : 'USD',
      input_per_million: typeof item.input_per_million === 'string' ? item.input_per_million : '',
      output_per_million: typeof item.output_per_million === 'string' ? item.output_per_million : '',
      unit_price: typeof item.unit_price === 'string' ? item.unit_price : '',
      extra
    });
  }
  return rows;
}

export function serializePricingOverrides(rows: PricingOverrideRow[]): string {
  if (!rows.length) return '';
  const entries = rows.map((row) => {
    const entry: Record<string, unknown> = {
      ...row.extra,
      provider_kind: row.provider_kind.trim(),
      model: row.model.trim(),
      operation: row.operation.trim() || 'generation',
      currency: row.currency.trim() || 'USD'
    };
    if (row.input_per_million.trim()) entry.input_per_million = row.input_per_million.trim();
    if (row.output_per_million.trim()) entry.output_per_million = row.output_per_million.trim();
    if (row.unit_price.trim()) entry.unit_price = row.unit_price.trim();
    return entry;
  });
  return JSON.stringify(entries, null, 2);
}
