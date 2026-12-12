import type { MCPServer, MCPServerUpdate } from './serverApi.js';
import { validated, wholeNumber, type Validation } from '#lib/editing/validation.js';

export type ServerPricingForm = {
  unitPrice: string;
  toolPrices: Record<string, string>;
  callsPerMinute: string;
  maxConcurrency: string;
  perKeyCallsPerMinute: string;
  perKeyMaxConcurrency: string;
};
const pricePattern = /^[0-9]{1,12}(\.[0-9]{1,12})?$/;
export function serverPricingForm(server: MCPServer): ServerPricingForm {
  return {
    unitPrice: server.unit_price ?? '',
    toolPrices: { ...server.tool_prices },
    callsPerMinute: String(server.calls_per_minute),
    maxConcurrency: String(server.max_concurrency),
    perKeyCallsPerMinute: String(server.per_key_calls_per_minute),
    perKeyMaxConcurrency: String(server.per_key_max_concurrency)
  };
}
export type ServerPricingField = Exclude<keyof ServerPricingForm, 'toolPrices'> | `toolPrice:${string}`;
type CatalogTools = readonly { name: string }[];
type ServerPricing = Pick<
  MCPServerUpdate,
  | 'unit_price'
  | 'tool_prices'
  | 'calls_per_minute'
  | 'max_concurrency'
  | 'per_key_calls_per_minute'
  | 'per_key_max_concurrency'
>;
function unitPriceError(price: string) {
  return !price || pricePattern.test(price)
    ? undefined
    : 'Use a non-negative decimal unit price, 0 for free, or blank for unpriced.';
}
function toolPriceError(name: string, price: string, tools: CatalogTools) {
  if (!price) return undefined;
  if (!tools.some((tool) => tool.name === name)) return `Price only certified tools. ${name} is not in the catalog.`;
  return pricePattern.test(price) ? undefined : `Use a non-negative decimal price for ${name}.`;
}
function limitError(raw: string, ceiling: number, label: string) {
  return wholeNumber(raw.trim(), { min: 1, max: ceiling }, `${label} must be a whole number from 1 to ${ceiling}.`);
}
export function validateServerPricing(
  tools: CatalogTools,
  form: ServerPricingForm
): Validation<ServerPricing, ServerPricingField> {
  const unitPrice = form.unitPrice.trim();
  const toolPrices = Object.entries(form.toolPrices).map(([name, raw]) => [name, raw.trim()] as const);
  return validated<ServerPricing, ServerPricingField>(
    {
      unitPrice: unitPriceError(unitPrice),
      ...Object.fromEntries(
        toolPrices.map(([name, price]) => [`toolPrice:${name}`, toolPriceError(name, price, tools)])
      ),
      callsPerMinute: limitError(form.callsPerMinute, 60000, 'Calls per minute'),
      maxConcurrency: limitError(form.maxConcurrency, 1024, 'Max concurrency'),
      perKeyCallsPerMinute: limitError(form.perKeyCallsPerMinute, 60000, 'Per-key calls per minute'),
      perKeyMaxConcurrency: limitError(form.perKeyMaxConcurrency, 1024, 'Per-key max concurrency')
    },
    () => ({
      unit_price: unitPrice || null,
      tool_prices: Object.fromEntries(toolPrices.filter(([, price]) => price)),
      calls_per_minute: Number(form.callsPerMinute),
      max_concurrency: Number(form.maxConcurrency),
      per_key_calls_per_minute: Number(form.perKeyCallsPerMinute),
      per_key_max_concurrency: Number(form.perKeyMaxConcurrency)
    })
  );
}
export type ServerPricingResult = { ok: true; input: MCPServerUpdate } | { ok: false; message: string };
export function serverPricingInput(
  server: Pick<MCPServer, 'name' | 'enabled' | 'endpoint'> & { catalog: { tools: CatalogTools } },
  form: ServerPricingForm
): ServerPricingResult {
  const prices = validateServerPricing(server.catalog.tools, form);
  if (!prices.ok) {
    const [message = ''] = Object.values(prices.fieldErrors).filter((error) => error !== undefined);
    return { ok: false, message };
  }
  const { name, endpoint, enabled } = server;
  return { ok: true, input: { name, endpoint, enabled, ...prices.value } };
}
