import { describe, expect, it } from 'vitest';
import {
  buildPlaygroundRequest,
  buildStrictBasicRequest,
  composeMessages,
  parseMaxOutputTokens,
  parseResponseSchema,
  parseRoutingPreferences,
  parseTemperature,
  parseTopP,
  parseTools
} from './validation';

describe('playground tool input', () => {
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
      error: 'Tools must be an array of name, description, and input_schema objects.'
    });
  });

  it('explains malformed JSON', () => {
    expect(parseTools('[invalid')).toEqual({ ok: false, error: 'Enter valid JSON.' });
  });
});

describe('playground structured responses', () => {
  it.each(['null', '[]', 'true', '42', '"object"'])('rejects a schema that is not an object: %s', (value) => {
    expect(parseResponseSchema(value)).toEqual({ ok: false, error: 'The response schema must be a JSON object.' });
  });

  it('explains malformed schema JSON', () => {
    expect(parseResponseSchema('{invalid')).toEqual({ ok: false, error: 'Enter valid JSON.' });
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

  it.each(['-0.01', '2.01', 'NaN', 'Infinity'])('rejects an invalid temperature %s', (value) => {
    expect(parseTemperature(value)).toEqual({ ok: false, error: 'Temperature must be from 0 through 2.' });
  });

  it.each([
    ['1', 1],
    [' 42 ', 42],
    ['1000001', 1000001],
    ['1048576', 1048576]
  ])('accepts an output token limit of %s', (value, expected) => {
    expect(parseMaxOutputTokens(value)).toEqual({ ok: true, value: expected });
  });

  it.each(['0', '-1', '1.5', '1048577', 'Infinity', 'invalid'])('rejects an invalid output token limit %s', (value) => {
    expect(parseMaxOutputTokens(value)).toEqual({
      ok: false,
      error: 'Maximum output tokens must be from 1 through 1048576.'
    });
  });

  it('omits blank optional limits', () => {
    expect(parseTemperature('  ')).toEqual({ ok: true, value: undefined });
    expect(parseTopP('  ')).toEqual({ ok: true, value: undefined });
    expect(parseMaxOutputTokens('  ')).toEqual({ ok: true, value: undefined });
  });

  it.each([
    ['0', 0],
    [' 0.9 ', 0.9],
    ['1', 1]
  ])('accepts a top_p of %s', (value, expected) => {
    expect(parseTopP(value)).toEqual({ ok: true, value: expected });
  });

  it.each(['-0.01', '1.01', 'NaN', 'Infinity'])('rejects an invalid top_p %s', (value) => {
    expect(parseTopP(value)).toEqual({ ok: false, error: 'Top P must be from 0 through 1.' });
  });

  it('builds a multi-turn request with system and top_p', () => {
    const built = buildPlaygroundRequest({
      advanced: false,
      model: 'support-chat',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: '',
      system: 'Be brief.',
      messages: [
        { role: 'user', content: 'Hi' },
        { role: 'assistant', content: 'Hello' },
        { role: 'user', content: 'More' }
      ],
      mode: 'text',
      temperature: '0.2',
      topP: '0.9',
      maxOutputTokens: '512',
      toolsJson: '',
      schemaJson: '',
      stream: true
    });
    expect(built).toMatchObject({
      ok: true,
      value: {
        model: 'support-chat',
        system: 'Be brief.',
        messages: [
          { role: 'user', content: 'Hi' },
          { role: 'assistant', content: 'Hello' },
          { role: 'user', content: 'More' }
        ],
        surface: 'openai',
        stream: true,
        temperature: 0.2,
        top_p: 0.9,
        max_output_tokens: 512
      }
    });
  });
});

describe('playground routing preferences', () => {
  it.each(['{invalid', '[]', 'null', '"text"'])('rejects non-object routing preferences %s', (value) => {
    expect(parseRoutingPreferences(value)).toEqual({ ok: false, error: 'Routing preferences must be a JSON object.' });
  });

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

describe('playground multimodal image attachments', () => {
  const samplePng =
    'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=';

  it('preserves image-only turns in composeMessages and attaches prompt images', () => {
    const composed = composeMessages(
      [
        { role: 'user', content: '', attachments: [{ url: samplePng, mime_type: 'image/png' }] },
        { role: 'assistant', content: 'A pixel.' }
      ],
      '',
      [{ url: 'https://example.com/next.png' }]
    );
    expect(composed).toHaveLength(3);
    expect(composed[0]?.attachments).toHaveLength(1);
    expect(composed[2]).toEqual({ role: 'user', content: '', attachments: [{ url: 'https://example.com/next.png' }] });
  });

  it('builds a single-turn playground request with image attachments and empty text', () => {
    const built = buildPlaygroundRequest({
      advanced: false,
      model: 'vision-route',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: '',
      inputAttachments: [{ url: samplePng, mime_type: 'image/png', filename: 'pixel.png' }],
      mode: 'text',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: '',
      stream: false
    });
    expect(built).toMatchObject({
      ok: true,
      value: {
        model: 'vision-route',
        input: '',
        attachments: [{ url: samplePng, mime_type: 'image/png', filename: 'pixel.png' }]
      }
    });
  });

  it('encodes strict basic requests with OpenAI multimodal content parts', () => {
    const built = buildStrictBasicRequest({
      model: 'strict-vision',
      input: 'Describe this',
      inputAttachments: [{ url: 'https://example.com/photo.jpg' }],
      mode: 'text',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: ''
    });
    expect(built.ok).toBe(true);
    if (built.ok) {
      expect(built.value).toMatchObject({
        model: 'strict-vision',
        messages: [
          {
            role: 'user',
            content: [
              { type: 'text', text: 'Describe this' },
              { type: 'image_url', image_url: { url: 'https://example.com/photo.jpg' } }
            ]
          }
        ]
      });
    }
  });
});
