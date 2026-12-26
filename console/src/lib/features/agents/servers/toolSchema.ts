import { isJsonObject } from '#lib/editing/json.js';

export type SchemaPropertySummary = {
  name: string;
  type: string;
  required: boolean;
  description: string;
  enumValues?: unknown[];
  defaultValue?: unknown;
};

function schemaTypes(node: Record<string, unknown>): string[] {
  if (typeof node.type === 'string') return [node.type];
  if (Array.isArray(node.type)) {
    return node.type.filter((item): item is string => typeof item === 'string');
  }
  return [];
}

function sampleValueForSchema(schema: unknown, depth = 0): unknown {
  if (!isJsonObject(schema) || depth > 4) return {};

  if ('const' in schema) return schema.const;
  if ('default' in schema) return schema.default;
  if (Array.isArray(schema.examples) && schema.examples.length > 0) return schema.examples[0];
  if (Array.isArray(schema.enum) && schema.enum.length > 0) return schema.enum[0];

  const types = schemaTypes(schema).filter((type) => type !== 'null');
  const primary = types[0];

  if (primary === 'object' || (!primary && isJsonObject(schema.properties))) {
    return sampleObjectFromSchema(schema, depth + 1);
  }
  if (primary === 'array') {
    const minItems = typeof schema.minItems === 'number' && schema.minItems > 0 ? Math.min(schema.minItems, 3) : 0;
    if (minItems === 0) return [];
    const itemSchema = isJsonObject(schema.items) ? schema.items : {};
    return Array.from({ length: minItems }, () => sampleValueForSchema(itemSchema, depth + 1));
  }
  if (primary === 'integer' || primary === 'number') {
    if (typeof schema.minimum === 'number') return schema.minimum;
    if (typeof schema.exclusiveMinimum === 'number') return schema.exclusiveMinimum + 1;
    return primary === 'integer' ? 1 : 0;
  }
  if (primary === 'boolean') {
    return false;
  }
  if (primary === 'string') {
    if (schema.format === 'email') return 'user@example.com';
    if (schema.format === 'uri' || schema.format === 'url') return 'https://example.com';
    if (schema.format === 'uuid') return '00000000-0000-0000-0000-000000000000';
    if (schema.format === 'date') return '2026-01-01';
    if (schema.format === 'date-time') return '2026-01-01T00:00:00Z';
    const minLength = typeof schema.minLength === 'number' && schema.minLength > 0 ? schema.minLength : 0;
    if (minLength > 0) return 'a'.repeat(Math.min(minLength, 16));
    return '';
  }

  return '';
}

function sampleObjectFromSchema(schema: Record<string, unknown>, depth: number): Record<string, unknown> {
  const properties = isJsonObject(schema.properties) ? schema.properties : {};
  const required = Array.isArray(schema.required)
    ? schema.required.filter((key): key is string => typeof key === 'string')
    : [];

  const result: Record<string, unknown> = {};
  for (const key of required) {
    const propSchema = key in properties ? properties[key] : {};
    result[key] = sampleValueForSchema(propSchema, depth);
  }
  return result;
}

export function sampleArgumentsForSchema(schema: unknown): Record<string, unknown> {
  if (!isJsonObject(schema)) return {};
  return sampleObjectFromSchema(schema, 0);
}

export function extractSchemaProperties(schema: unknown): SchemaPropertySummary[] {
  if (!isJsonObject(schema) || !isJsonObject(schema.properties)) return [];
  const requiredSet = new Set(
    Array.isArray(schema.required) ? schema.required.filter((item): item is string => typeof item === 'string') : []
  );

  return Object.entries(schema.properties).map(([name, raw]) => {
    const node = isJsonObject(raw) ? raw : {};
    const types = schemaTypes(node);
    const typeLabel =
      types.length > 0 ? types.join(' | ') : Array.isArray(node.enum) ? 'enum' : 'const' in node ? 'const' : 'any';
    return {
      name,
      type: typeLabel,
      required: requiredSet.has(name),
      description: typeof node.description === 'string' ? node.description : '',
      enumValues: Array.isArray(node.enum) ? node.enum : undefined,
      defaultValue: 'default' in node ? node.default : undefined
    };
  });
}
