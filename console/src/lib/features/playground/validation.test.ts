import { describe, expect, it } from 'vitest';
import {
  buildPlaygroundRequest,
  buildStrictBasicRequest,
  composeMessages,
  parseMaxOutputTokens,
  parseResponseFormat,
  parseResponseSchema,
  parseRoutingPreferences,
  parseTemperature,
  parseToolChoice,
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

describe('playground tool choice, response format, and tool turns', () => {
  const weatherToolsJson = JSON.stringify([
    {
      name: 'get_weather',
      description: 'Get weather',
      input_schema: { type: 'object', properties: { city: { type: 'string' } } }
    }
  ]);

  it('validates and serializes tool_choice modes and named functions', () => {
    const tools = [{ name: 'get_weather', input_schema: { type: 'object' } }];
    expect(parseToolChoice('auto', tools)).toEqual({ ok: true, value: 'auto' });
    expect(parseToolChoice('none', tools)).toEqual({ ok: true, value: 'none' });
    expect(parseToolChoice('required', tools)).toEqual({ ok: true, value: 'required' });
    expect(parseToolChoice('tool:get_weather', tools)).toEqual({
      ok: true,
      value: { type: 'function', function: { name: 'get_weather' } }
    });
    expect(parseToolChoice('auto', [])).toEqual({ ok: true, value: undefined });
    expect(parseToolChoice('required', [])).toEqual({
      ok: false,
      error: 'Add at least one tool before setting tool choice.'
    });
    expect(parseToolChoice('tool:missing', tools)).toEqual({
      ok: false,
      error: 'Select a defined tool for tool choice.'
    });
  });

  it('parses text, json_object, and json_schema response formats', () => {
    expect(parseResponseFormat('text', '{"type":"object"}')).toEqual({ ok: true, value: undefined });
    expect(parseResponseFormat('json_object', '{invalid')).toEqual({ ok: true, value: { type: 'json_object' } });
    expect(parseResponseFormat('json_schema', '{"type":"object"}')).toEqual({
      ok: true,
      value: { type: 'json_schema', name: 'playground_response', strict: true, schema: { type: 'object' } }
    });
  });

  it('preserves assistant tool_calls with empty content and tool turns in composeMessages', () => {
    const composed = composeMessages(
      [
        { role: 'user', content: 'Weather in Paris?' },
        {
          role: 'assistant',
          content: '',
          tool_calls: [{ id: 'call_1', name: 'get_weather', arguments: '{"city":"Paris"}' }]
        },
        { role: 'tool', tool_call_id: 'call_1', content: '{"temp_c":22}' }
      ],
      ''
    );
    expect(composed).toHaveLength(3);
    expect(composed[1]?.tool_calls).toHaveLength(1);
    expect(composed[2]?.tool_call_id).toBe('call_1');
  });

  it('serializes tool_choice and json_object in buildPlaygroundRequest and buildStrictBasicRequest', () => {
    const standardTools = buildPlaygroundRequest({
      advanced: false,
      model: 'tool-route',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: 'Weather in Paris?',
      mode: 'tools',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: weatherToolsJson,
      toolChoice: 'tool:get_weather',
      schemaJson: '',
      stream: false
    });
    expect(standardTools).toMatchObject({
      ok: true,
      value: { tool_choice: { type: 'function', function: { name: 'get_weather' } } }
    });

    const standardJsonObject = buildPlaygroundRequest({
      advanced: false,
      model: 'json-route',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: 'Return JSON',
      mode: 'structured',
      responseFormat: 'json_object',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: '{ignored',
      stream: false
    });
    expect(standardJsonObject).toMatchObject({ ok: true, value: { response_format: { type: 'json_object' } } });

    const strictJsonObject = buildStrictBasicRequest({
      model: 'strict-route',
      input: 'Return JSON',
      mode: 'structured',
      responseFormat: 'json_object',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: ''
    });
    expect(strictJsonObject).toMatchObject({ ok: true, value: { response_format: { type: 'json_object' } } });

    const strictNamedTool = buildStrictBasicRequest({
      model: 'strict-route',
      input: 'Weather?',
      mode: 'tools',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: weatherToolsJson,
      toolChoice: 'required',
      schemaJson: ''
    });
    expect(strictNamedTool).toMatchObject({ ok: true, value: { tool_choice: 'required' } });
  });
});

describe('playground MCP tool sources and run limits', () => {
  it('builds a request with published toolsets, live mode, run limits, and approved tools', () => {
    const built = buildPlaygroundRequest({
      advanced: false,
      model: 'support-chat',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: 'Close ticket 123',
      mode: 'tools',
      toolSource: 'toolsets',
      selectedToolsetIds: ['11111111-1111-4111-8111-111111111111'],
      toolExecutionMode: 'live',
      maxIterations: '4',
      maxToolCalls: '8',
      approvedTools: ['close_ticket'],
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: '',
      stream: false
    });

    expect(built).toMatchObject({
      ok: true,
      value: {
        model: 'support-chat',
        input: 'Close ticket 123',
        surface: 'openai',
        toolsets: ['11111111-1111-4111-8111-111111111111'],
        tool_execution_mode: 'live',
        run_limits: { max_iterations: 4, max_tool_calls: 8 },
        approved_tools: ['close_ticket']
      }
    });
  });

  it('requires at least one selected MCP server when MCP servers source is active', () => {
    const built = buildPlaygroundRequest({
      advanced: false,
      model: 'support-chat',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: 'Check status',
      mode: 'tools',
      toolSource: 'mcp_servers',
      selectedMcpServerIds: [],
      toolExecutionMode: 'validate',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: '',
      stream: false
    });

    expect(built).toEqual({ ok: false, error: 'Select at least one registered MCP server.' });
  });

  it('validates run limits bounds', () => {
    const built = buildPlaygroundRequest({
      advanced: false,
      model: 'support-chat',
      surface: 'openai',
      operation: 'generation',
      routing: '{}',
      rawJson: '{}',
      input: 'Check status',
      mode: 'tools',
      toolSource: 'mcp_servers',
      selectedMcpServerIds: ['22222222-2222-4222-8222-222222222222'],
      toolExecutionMode: 'validate',
      maxIterations: '99',
      temperature: '',
      maxOutputTokens: '',
      toolsJson: '',
      schemaJson: '',
      stream: false
    });

    expect(built).toEqual({ ok: false, error: 'Max iterations must be an integer from 1 through 16.' });
  });
});
