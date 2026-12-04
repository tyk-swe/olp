import { describe, expect, it } from 'vitest';
import {
  parseMaxOutputTokens,
  parseResponseSchema,
  parseRoutingPreferences,
  parseTemperature,
  parseTools
} from './validation';

describe('playground tool input', () => {
  it('omits blank input and keeps only the supported fields from valid tools', () => {
    expect(parseTools('  ')).toEqual({ ok: true, value: undefined });
    expect(
      parseTools(
        JSON.stringify([
          {
            name: ' weather ',
            description: 'Look up conditions',
            input_schema: {
              type: 'object',
              properties: { city: { type: 'string' } }
            },
            extra: true
          },
          { name: 'time', input_schema: { type: 'object' } }
        ])
      )
    ).toEqual({
      ok: true,
      value: [
        {
          name: 'weather',
          description: 'Look up conditions',
          input_schema: {
            type: 'object',
            properties: { city: { type: 'string' } }
          }
        },
        { name: 'time', input_schema: { type: 'object' } }
      ]
    });
  });

  it.each([
    '{}',
    '[null]',
    '[{}]',
    '[{"name":" ","input_schema":{}}]',
    '[{"name":"tool"}]',
    '[{"name":"tool","description":3,"input_schema":{}}]'
  ])('rejects an invalid tools value %s', (value) => {
    expect(parseTools(value)).toEqual({
      ok: false,
      error:
        'Tools must be an array of name, description, and input_schema objects.'
    });
  });

  it('explains malformed JSON', () => {
    expect(parseTools('[invalid')).toEqual({
      ok: false,
      error: 'Enter valid JSON.'
    });
  });
});

describe('playground structured responses', () => {
  it('omits blank input or wraps a valid schema for a strict response', () => {
    const schema = {
      type: 'object',
      properties: { answer: { type: 'string' } }
    };

    expect(parseResponseSchema('  ')).toEqual({ ok: true, value: undefined });
    expect(parseResponseSchema(JSON.stringify(schema))).toEqual({
      ok: true,
      value: {
        type: 'json_schema',
        name: 'playground_response',
        strict: true,
        schema
      }
    });
  });

  it.each(['null', '[]', 'true', '42', '"object"'])(
    'rejects a schema that is not an object: %s',
    (value) => {
      expect(parseResponseSchema(value)).toEqual({
        ok: false,
        error: 'The response schema must be a JSON object.'
      });
    }
  );

  it('explains malformed schema JSON', () => {
    expect(parseResponseSchema('{invalid')).toEqual({
      ok: false,
      error: 'Enter valid JSON.'
    });
  });
});

describe('playground generation limits', () => {
  it.each([
    ['0', 0],
    [' 1.25 ', 1.25],
    ['2', 2]
  ])('accepts a temperature of %s', (value, expected) => {
    expect(parseTemperature(value)).toEqual({ ok: true, value: expected });
  });

  it.each(['-0.01', '2.01', 'NaN', 'Infinity'])(
    'rejects an invalid temperature %s',
    (value) => {
      expect(parseTemperature(value)).toEqual({
        ok: false,
        error: 'Temperature must be from 0 through 2.'
      });
    }
  );

  it.each([
    ['1', 1],
    [' 42 ', 42],
    ['1000001', 1000001],
    ['1048576', 1048576]
  ])('accepts an output token limit of %s', (value, expected) => {
    expect(parseMaxOutputTokens(value)).toEqual({ ok: true, value: expected });
  });

  it.each(['0', '-1', '1.5', '1048577', 'Infinity', 'invalid'])(
    'rejects an invalid output token limit %s',
    (value) => {
      expect(parseMaxOutputTokens(value)).toEqual({
        ok: false,
        error: 'Maximum output tokens must be from 1 through 1048576.'
      });
    }
  );

  it('omits blank optional limits', () => {
    expect(parseTemperature('  ')).toEqual({ ok: true, value: undefined });
    expect(parseMaxOutputTokens('  ')).toEqual({ ok: true, value: undefined });
  });
});

describe('playground routing preferences', () => {
  it('accepts a valid routing preferences object and applies schema defaults', () => {
    expect(
      parseRoutingPreferences(
        '{"ignore":["provider-a"],"strategy":"price","max_price":{"input_per_million":"2.5"}}'
      )
    ).toEqual({
      ok: true,
      value: {
        allow_fallbacks: null,
        deny_data_collection: false,
        ignore: ['provider-a'],
        max_price: {
          input_per_million: '2.5',
          output_per_million: null,
          unit_price: null
        },
        only: null,
        order: null,
        preferred_max_latency_ms: null,
        preferred_min_throughput: null,
        quantizations: null,
        regions: null,
        require_parameters: false,
        require_zero_data_retention: false,
        strategy: 'price',
        max_cost: null
      }
    });
  });

  it.each(['{invalid', '[]', 'null', '"text"'])(
    'rejects non-object routing preferences %s',
    (value) => {
      expect(parseRoutingPreferences(value)).toEqual({
        ok: false,
        error: 'Routing preferences must be a JSON object.'
      });
    }
  );

  it.each([
    ['{"unknown_key":true}', 'Unknown routing preference "unknown_key".'],
    ['{"ignore":"provider-a"}', 'array of strings'],
    ['{"strategy":"invalid"}', 'not a supported strategy'],
    ['{"priority":"urgent"}', 'not a supported priority'],
    ['{"max_price":"2.5"}', 'JSON object'],
    ['{"preferred_max_latency_ms":1.5}', 'integer']
  ])('rejects malformed preference field %s', (value, pattern) => {
    const result = parseRoutingPreferences(value);
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.error).toContain(pattern);
  });
});
