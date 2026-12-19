import { beforeEach, describe, expect, it, vi } from 'vitest';
import { gatewayFetch } from '#lib/management/gateway.js';
import { stringifyNativeJSON, type NativeObject } from '#lib/nativeJson.js';
import { continuationVersion, nativeChatRequest, recoverTurn, streamTurn, unaryTurn } from './browserContinuation';

vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

const submission = '123.00000000-0000-4000-8000-000000000001';
const handle = `continuation_${'a'.repeat(32)}`;
const source =
  '{"messages":[{"role":"user","content":"Weather?"}],' +
  '"tools":[{"type":"function","function":{"name":"lookup"}}],' +
  '"stream_options":{"include_usage":true},"seed":9007199254740993}';

function validChatRequest(body = source, route = 'weather'): NativeObject {
  const outcome = nativeChatRequest(body, route);
  if (!outcome.ok) throw new Error(outcome.error);
  return outcome.value;
}

beforeEach(() => {
  vi.mocked(gatewayFetch).mockReset();
});

describe('native chat requests', () => {
  it('binds the selected route without losing native number precision', () => {
    const outcome = nativeChatRequest(source, 'weather');

    expect(outcome.ok).toBe(true);
    if (!outcome.ok) return;
    expect(stringifyNativeJSON(outcome.value)).toContain('"model":"weather"');
    expect(stringifyNativeJSON(outcome.value)).toContain('"seed":9007199254740993');
  });

  it.each([
    ['{bad json}', 'Expected'],
    ['[]', 'JSON object'],
    ['{"model":"other","messages":[{}],"tools":[{}]}', 'another route'],
    ['{"messages":[],"tools":[{}]}', 'ordered messages'],
    ['{"messages":[{}],"tools":[]}', 'nonempty tools']
  ])('rejects an invalid request before dispatch', (body, reason) => {
    const outcome = nativeChatRequest(body, 'weather');

    expect(outcome.ok).toBe(false);
    if (!outcome.ok) expect(outcome.error).toContain(reason);
    expect(gatewayFetch).not.toHaveBeenCalled();
  });
});

describe('streamed continuation', () => {
  it.each([
    [`data: ${JSON.stringify({ olp: { version: continuationVersion }, choices: [] })}\n\n`, 'no terminal marker'],
    [
      `data: ${JSON.stringify({ olp: { version: continuationVersion }, choices: [] })}\n\ndata: [DONE]\n\n`,
      'before a ready continuation'
    ],
    [
      `data: ${JSON.stringify({ olp: { version: continuationVersion, ready: true, handle }, choices: [{ delta: {}, finish_reason: 'tool_calls' }] })}\n\ndata: [DONE]\n\n`,
      'does not match the observed calls'
    ],
    ['data: [DONE]\n\ndata: {}\n\n', 'followed [DONE]']
  ])('rejects an incomplete or inconsistent delivery', async (body, reason) => {
    vi.mocked(gatewayFetch).mockResolvedValueOnce(new Response(body));

    await expect(streamTurn('olp_test', validChatRequest(), submission)).rejects.toThrow(reason);
  });

  it('does not expose an upstream error body', async () => {
    vi.mocked(gatewayFetch).mockResolvedValueOnce(
      new Response('{"error":{"message":"secret credential"}}', { status: 502 })
    );

    await expect(streamTurn('olp_test', validChatRequest(), submission)).rejects.toThrow(
      'Public inference request failed (502).'
    );
  });
});

describe('follow-up and recovery', () => {
  const assistant = { role: 'assistant', content: 'It is raining.' };
  const delivery = {
    olp: {
      version: continuationVersion,
      ready: true,
      handle,
      observations: [{ index: 0, type: 'text', phase: 'end' }],
      native_usage: { output_tokens: 12 }
    },
    choices: [{ message: assistant, finish_reason: 'stop' }]
  };
  const committedTurn = (request: NativeObject, overrides: Record<string, unknown> = {}) => ({
    submission,
    handle,
    request,
    assistant,
    observations: [{ index: 0, type: 'text', phase: 'end' }],
    finish: 'stop',
    nativeUsageRaw: '{"output_tokens":12}',
    ...overrides
  });

  const recovery = {
    version: continuationVersion,
    state: 'ready',
    handle,
    assistant,
    delivery: { stream: false, body: delivery }
  };

  it('recovers a committed streamed delivery', async () => {
    const request = validChatRequest();
    const streamed = {
      ...recovery,
      delivery: {
        stream: true,
        frames: [
          {
            olp: { version: continuationVersion, ready: true, handle },
            choices: [{ delta: { content: assistant.content }, finish_reason: 'stop' }]
          }
        ]
      }
    };
    vi.mocked(gatewayFetch).mockResolvedValueOnce(new Response(JSON.stringify(streamed)));

    await expect(recoverTurn('olp_test', submission, request)).resolves.toEqual(
      committedTurn(request, { observations: [], nativeUsageRaw: undefined })
    );
  });

  it.each([
    { saved: { ...recovery, state: 'pending' }, reason: 'no ready delivery' },
    { saved: { ...recovery, assistant: { ...assistant, content: 'different' } }, reason: 'assistant does not match' },
    { saved: { ...recovery, handle: `continuation_${'b'.repeat(32)}` }, reason: 'handle does not match' }
  ])('rejects a recovery that does not match committed work', async ({ saved, reason }) => {
    vi.mocked(gatewayFetch).mockResolvedValueOnce(new Response(JSON.stringify(saved)));

    await expect(recoverTurn('olp_test', submission, validChatRequest())).rejects.toThrow(reason);
    expect(vi.mocked(gatewayFetch).mock.calls[0]?.[1]?.method).toBe('GET');
  });

  it('reports a key policy refusal without exposing the upstream body', async () => {
    vi.mocked(gatewayFetch).mockResolvedValueOnce(
      new Response('{"error":{"code":"policy_conflict","message":"secret credential"}}', { status: 403 })
    );

    await expect(unaryTurn('olp_test', validChatRequest(), submission, handle)).rejects.toThrow(
      'This key needs provider-state permission.'
    );
  });
});
