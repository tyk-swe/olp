import { describe, expect, it } from 'vitest';
import { extractSchemaProperties, sampleArgumentsForSchema } from './toolSchema.js';

describe('toolSchema helpers', () => {
  it('builds a sample object matching required schema keys and constraints', () => {
    const schema = {
      type: 'object',
      required: ['query', 'limit', 'mode', 'nested'],
      properties: {
        query: { type: 'string', minLength: 3 },
        limit: { type: 'integer', minimum: 5 },
        mode: { type: 'string', enum: ['fast', 'accurate'] },
        optional_flag: { type: 'boolean' },
        nested: { type: 'object', required: ['uri'], properties: { uri: { type: 'string', format: 'uri' } } }
      }
    };

    expect(sampleArgumentsForSchema(schema)).toEqual({
      query: 'aaa',
      limit: 5,
      mode: 'fast',
      nested: { uri: 'https://example.com' }
    });
  });

  it('returns an empty object for schemas without required fields', () => {
    expect(sampleArgumentsForSchema({ type: 'object', properties: { q: { type: 'string' } } })).toEqual({});
    expect(sampleArgumentsForSchema(null)).toEqual({});
  });

  it('extracts property summaries with required flags and descriptions', () => {
    const props = extractSchemaProperties({
      type: 'object',
      required: ['query'],
      properties: {
        query: { type: 'string', description: 'Search terms' },
        limit: { type: ['integer', 'null'], default: 10 }
      }
    });

    expect(props).toEqual([
      {
        name: 'query',
        type: 'string',
        required: true,
        description: 'Search terms',
        enumValues: undefined,
        defaultValue: undefined
      },
      {
        name: 'limit',
        type: 'integer | null',
        required: false,
        description: '',
        enumValues: undefined,
        defaultValue: 10
      }
    ]);
  });
});
