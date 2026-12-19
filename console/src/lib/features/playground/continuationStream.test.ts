import { describe, expect, it } from 'vitest';
import { parseAssistant, parseContinuationChunk } from './continuationStream';

describe('handles and assistant parsing', () => {
  it('parses assistant messages with and without function tool calls', () => {
    expect(parseAssistant({ role: 'assistant', content: 'hi' })).toEqual({ role: 'assistant', content: 'hi' });
    expect(
      parseAssistant({
        role: 'assistant',
        content: '',
        tool_calls: [{ id: 'call_1', type: 'function', function: { name: 'lookup', arguments: '{"q":"a"}' } }]
      })
    ).toEqual({
      role: 'assistant',
      content: '',
      tool_calls: [{ id: 'call_1', type: 'function', function: { name: 'lookup', arguments: '{"q":"a"}' } }]
    });
    expect(() => parseAssistant({ role: 'user', content: 'hi' })).toThrow('Incomplete assistant continuation.');
    expect(() =>
      parseAssistant({
        role: 'assistant',
        content: '',
        tool_calls: [{ id: 'c1', type: 'custom', function: { name: 'f', arguments: '{}' } }]
      })
    ).toThrow('Unsupported assistant tool type.');
  });
});

describe('readContinuationFrames SSE framing', () => {
  it('rejects continuation chunks with another version', () => {
    expect(() => parseContinuationChunk(JSON.stringify({ olp: { version: 'other-v2' }, choices: [] }))).toThrow(
      'another continuation version'
    );
  });
});
