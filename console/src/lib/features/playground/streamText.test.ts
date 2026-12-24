import { describe, expect, it } from 'vitest';
import { extractStreamText } from './streamText';

describe('extractStreamText', () => {
  it('extracts OpenAI chat completion delta content', () => {
    const frame =
      'data: {"choices":[{"delta":{"content":"Hello "}}]}\n\ndata: {"choices":[{"delta":{"content":"world"}}]}\n\ndata: [DONE]\n\n';
    expect(extractStreamText(frame)).toBe('Hello world');
  });

  it('extracts Anthropic content_block_delta text', () => {
    const frame =
      'event: content_block_delta\ndata: {"type":"content_block_delta","delta":{"type":"text_delta","text":"Inspect Retry-After"}}\n\n';
    expect(extractStreamText(frame)).toBe('Inspect Retry-After');
  });

  it('extracts Gemini candidate parts text', () => {
    const frame = 'data: {"candidates":[{"content":{"parts":[{"text":"Step 1. "},{"text":"Step 2."}]}}]}\n\n';
    expect(extractStreamText(frame)).toBe('Step 1. Step 2.');
  });

  it('extracts OpenAI Responses API output_text delta', () => {
    const frame = 'data: {"type":"response.output_text.delta","delta":"Response chunk"}\n\n';
    expect(extractStreamText(frame)).toBe('Response chunk');
  });

  it('ignores malformed JSON and non-text frames', () => {
    expect(extractStreamText('data: {not json}\n\ndata: {"choices":[{"delta":{}}]}\n\n')).toBe('');
  });
});
