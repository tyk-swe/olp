import { isJsonObject, parseJsonObject } from '#lib/editing/json.js';
import { ADMISSION_PRIORITIES } from '#lib/management/enums.js';
import type { PlaygroundRequest } from './api';
import { fail, type Outcome } from './publicGateway';

type RoutingPreferences = NonNullable<PlaygroundRequest['routing']>;
type RoutingStrategy = NonNullable<RoutingPreferences['strategy']>;
type AdmissionPriority = NonNullable<RoutingPreferences['priority']>;
type PriceCeiling = NonNullable<RoutingPreferences['max_price']>;

const routingStrategies: Record<RoutingStrategy, true> = {
  weighted: true,
  price: true,
  latency: true,
  throughput: true,
  capacity: true,
  bounded_cost: true
};
const admissionPrioritySet = new Set<string>(ADMISSION_PRIORITIES);
const routingPreferenceKeys = new Set<string>([
  'allow_fallbacks',
  'deny_data_collection',
  'ignore',
  'max_attempts',
  'max_price',
  'only',
  'order',
  'preferred_max_latency_ms',
  'preferred_min_throughput',
  'quantizations',
  'regions',
  'require_parameters',
  'require_zero_data_retention',
  'strategy',
  'priority',
  'max_cost'
]);
const priceCeilingKeys = new Set<string>([
  'input_per_million',
  'output_per_million',
  'unit_price'
]);

function nullableStringArray(
  value: unknown,
  field: string
): Outcome<string[] | null> {
  if (value === undefined || value === null) return { ok: true, value: null };
  if (
    !Array.isArray(value) ||
    !value.every((item): item is string => typeof item === 'string')
  )
    return fail(`Routing preference "${field}" must be an array of strings.`);
  return { ok: true, value };
}

function nullableBoolean(
  value: unknown,
  field: string
): Outcome<boolean | null> {
  if (value === undefined || value === null) return { ok: true, value: null };
  if (typeof value !== 'boolean')
    return fail(`Routing preference "${field}" must be a boolean.`);
  return { ok: true, value };
}

function defaultBoolean(value: unknown, field: string): Outcome<boolean> {
  if (value === undefined) return { ok: true, value: false };
  if (typeof value !== 'boolean')
    return fail(`Routing preference "${field}" must be a boolean.`);
  return { ok: true, value };
}

function nullableInteger(
  value: unknown,
  field: string
): Outcome<number | null> {
  if (value === undefined || value === null) return { ok: true, value: null };
  if (typeof value !== 'number' || !Number.isInteger(value))
    return fail(`Routing preference "${field}" must be an integer.`);
  return { ok: true, value };
}

function nullableString(value: unknown, field: string): Outcome<string | null> {
  if (value === undefined || value === null) return { ok: true, value: null };
  if (typeof value !== 'string')
    return fail(`Routing preference "${field}" must be a string.`);
  return { ok: true, value };
}

function parsePriceCeiling(value: unknown): Outcome<PriceCeiling | null> {
  if (value === undefined || value === null) return { ok: true, value: null };
  if (!isJsonObject(value))
    return fail('Routing preference "max_price" must be a JSON object.');
  const unknown = Object.keys(value).find((key) => !priceCeilingKeys.has(key));
  if (unknown !== undefined)
    return fail(`Unknown max_price field "${unknown}".`);
  const input = nullableString(
    value.input_per_million,
    'max_price.input_per_million'
  );
  if (!input.ok) return input;
  const output = nullableString(
    value.output_per_million,
    'max_price.output_per_million'
  );
  if (!output.ok) return output;
  const unit = nullableString(value.unit_price, 'max_price.unit_price');
  if (!unit.ok) return unit;
  return {
    ok: true,
    value: {
      input_per_million: input.value,
      output_per_million: output.value,
      unit_price: unit.value
    }
  };
}

function parseRoutingStrategy(value: unknown): Outcome<RoutingStrategy | null> {
  if (value === undefined || value === null) return { ok: true, value: null };
  if (typeof value !== 'string' || !Object.hasOwn(routingStrategies, value))
    return fail('Routing preference "strategy" is not a supported strategy.');
  return { ok: true, value: value as RoutingStrategy };
}

function parseAdmissionPriority(
  value: unknown
): Outcome<AdmissionPriority | null | undefined> {
  if (value === undefined) return { ok: true, value: undefined };
  if (value === null) return { ok: true, value: null };
  if (typeof value !== 'string' || !admissionPrioritySet.has(value))
    return fail('Routing preference "priority" is not a supported priority.');
  return { ok: true, value: value as AdmissionPriority };
}

function parseListFields(parsed: Record<string, unknown>) {
  const ignore = nullableStringArray(parsed.ignore, 'ignore');
  if (!ignore.ok) return ignore;
  const only = nullableStringArray(parsed.only, 'only');
  if (!only.ok) return only;
  const order = nullableStringArray(parsed.order, 'order');
  if (!order.ok) return order;
  const quantizations = nullableStringArray(
    parsed.quantizations,
    'quantizations'
  );
  if (!quantizations.ok) return quantizations;
  const regions = nullableStringArray(parsed.regions, 'regions');
  if (!regions.ok) return regions;
  return {
    ok: true as const,
    value: {
      ignore: ignore.value ?? [],
      only: only.value,
      order: order.value,
      quantizations: quantizations.value,
      regions: regions.value
    }
  };
}

function parseScalarFields(parsed: Record<string, unknown>) {
  const allowFallbacks = nullableBoolean(
    parsed.allow_fallbacks,
    'allow_fallbacks'
  );
  if (!allowFallbacks.ok) return allowFallbacks;
  const denyData = defaultBoolean(
    parsed.deny_data_collection,
    'deny_data_collection'
  );
  if (!denyData.ok) return denyData;
  const requireParams = defaultBoolean(
    parsed.require_parameters,
    'require_parameters'
  );
  if (!requireParams.ok) return requireParams;
  const requireZdr = defaultBoolean(
    parsed.require_zero_data_retention,
    'require_zero_data_retention'
  );
  if (!requireZdr.ok) return requireZdr;
  const maxAttempts = nullableInteger(parsed.max_attempts, 'max_attempts');
  if (!maxAttempts.ok) return maxAttempts;
  const maxLatency = nullableInteger(
    parsed.preferred_max_latency_ms,
    'preferred_max_latency_ms'
  );
  if (!maxLatency.ok) return maxLatency;
  const minThroughput = nullableInteger(
    parsed.preferred_min_throughput,
    'preferred_min_throughput'
  );
  if (!minThroughput.ok) return minThroughput;
  const maxCost = nullableString(parsed.max_cost, 'max_cost');
  if (!maxCost.ok) return maxCost;
  return {
    ok: true as const,
    value: {
      allow_fallbacks: allowFallbacks.value,
      deny_data_collection: denyData.value,
      require_parameters: requireParams.value,
      require_zero_data_retention: requireZdr.value,
      ...(Object.hasOwn(parsed, 'max_attempts')
        ? { max_attempts: maxAttempts.value }
        : {}),
      preferred_max_latency_ms: maxLatency.value,
      preferred_min_throughput: minThroughput.value,
      max_cost: maxCost.value
    }
  };
}

export function parseRoutingPreferences(
  value: string
): Outcome<RoutingPreferences> {
  const parsed = parseJsonObject(value);
  if (!parsed) return fail('Routing preferences must be a JSON object.');
  const unknown = Object.keys(parsed).find(
    (key) => !routingPreferenceKeys.has(key)
  );
  if (unknown !== undefined)
    return fail(`Unknown routing preference "${unknown}".`);
  const lists = parseListFields(parsed);
  if (!lists.ok) return lists;
  const scalars = parseScalarFields(parsed);
  if (!scalars.ok) return scalars;
  const maxPrice = parsePriceCeiling(parsed.max_price);
  if (!maxPrice.ok) return maxPrice;
  const strategy = parseRoutingStrategy(parsed.strategy);
  if (!strategy.ok) return strategy;
  const priority = parseAdmissionPriority(parsed.priority);
  if (!priority.ok) return priority;
  return {
    ok: true,
    value: {
      ...lists.value,
      ...scalars.value,
      max_price: maxPrice.value,
      strategy: strategy.value,
      ...(priority.value !== undefined ? { priority: priority.value } : {})
    }
  };
}
