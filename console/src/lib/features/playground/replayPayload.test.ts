import { describe, expect, it } from 'vitest';
import { extractReplayFields } from './replayPayload';
import type { RequestPayload } from '#lib/features/usage/history/api.js';

function makePayload(overrides: Partial<RequestPayload> = {}): RequestPayload {
  return {
    request_id: '123e4567-e89b-12d3-a456-426614174000',
    policy_id: null,
    input: null,
    output: null,
    tool_calls: null,
    byte_size: 128,
    captured_at: '2026-01-01T12:00:00Z',
    expires_at: '2026-01-02T12:00:00Z',
    ...overrides
  };
}

describe('extractReplayFields', () => {
  it('extracts system prompt, prior turns, trailing user input, sampling params, and raw JSON from chat messages', () => {
    const fields = extractReplayFields(
      makePayload({
        input: {
          system: 'You are a concise billing assistant.',
          messages: [
            { role: 'user', content: 'Hi' },
            { role: 'assistant', content: 'Hello! How can I help?' },
            { role: 'user', content: 'Issue refund for [REDACTED_EMAIL]' }
          ],
          temperature: 0.2,
          top_p: 0.9,
          max_tokens: 512
        }
      })
    );

    expect(fields.systemPrompt).toBe('You are a concise billing assistant.');
    expect(fields.messages).toEqual([
      { role: 'user', content: 'Hi' },
      { role: 'assistant', content: 'Hello! How can I help?' }
    ]);
    expect(fields.input).toBe('Issue refund for [REDACTED_EMAIL]');
    expect(fields.temperature).toBe('0.2');
    expect(fields.topP).toBe('0.9');
    expect(fields.maxOutputTokens).toBe('512');
    expect(fields.rawJson).toContain('"Issue refund for [REDACTED_EMAIL]"');
  });

  it('extracts system role messages and Anthropic text blocks', () => {
    const fields = extractReplayFields(
      makePayload({
        input: {
          messages: [
            { role: 'system', content: 'Follow policy.' },
            {
              role: 'user',
              content: [
                { type: 'text', text: 'First line' },
                { type: 'text', text: 'Second line' }
              ]
            }
          ]
        }
      })
    );

    expect(fields.systemPrompt).toBe('Follow policy.');
    expect(fields.messages).toEqual([]);
    expect(fields.input).toBe('First line\nSecond line');
  });

  it('extracts responses-style string input and instructions', () => {
    const fields = extractReplayFields(
      makePayload({ input: { instructions: 'Be brief.', input: 'Summarize this incident.' } })
    );

    expect(fields.systemPrompt).toBe('Be brief.');
    expect(fields.messages).toEqual([]);
    expect(fields.input).toBe('Summarize this incident.');
  });

  it('returns empty fields when payload input is null', () => {
    const fields = extractReplayFields(makePayload({ input: null, output: 'only output' }));
    expect(fields).toEqual({ systemPrompt: '', messages: [], input: '', rawJson: null });
  });
});
