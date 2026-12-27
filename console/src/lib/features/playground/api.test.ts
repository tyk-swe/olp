import { describe, expect, it, vi } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { playgroundResponse } from './test/fixtures';
import {
  runPlayground,
  streamPlayground,
  type PlaygroundRequest,
  type PlaygroundStreamDone,
  type PlaygroundStreamProblem
} from './api';

const request: PlaygroundRequest = { model: 'route-a', input: 'Hello', surface: 'openai' };

function createStreamHandlers() {
  return {
    frame: vi.fn<(data: string) => void>(),
    done: vi.fn<(meta: PlaygroundStreamDone) => void>(),
    error: vi.fn<(problem: PlaygroundStreamProblem) => void>()
  };
}

describe('playground requests', () => {
  it('disables caching and returns the playground response', async () => {
    const response = playgroundResponse('Hello back', { id: 'result' });
    serve(async (received) => {
      route(received, 'POST', '/api/v1/playground');
      expect(received.cache).toBe('no-store');
      expect(received.headers.get('cache-control')).toBe('no-store');
      expect(await received.json()).toEqual(request);
      return json(response);
    });

    await expect(runPlayground(request)).resolves.toEqual(response);
  });

  it('forwards an optional AbortSignal on unary playground requests', async () => {
    const controller = new AbortController();
    let receivedSignal: AbortSignal | undefined;
    serve((received) => {
      route(received, 'POST', '/api/v1/playground');
      receivedSignal = received.signal;
      if (received.signal.aborted) {
        return Promise.reject(new DOMException('The operation was aborted.', 'AbortError'));
      }
      return new Promise<Response>((_, reject) => {
        received.signal.addEventListener('abort', () => {
          reject(new DOMException('The operation was aborted.', 'AbortError'));
        });
      });
    });

    const pending = runPlayground(request, controller.signal);
    controller.abort();

    await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
    expect(receivedSignal?.aborted).toBe(true);
  });

  it('decodes a native result alongside its original JSON', async () => {
    const text = 'x'.repeat(3 * 1024 * 1024);
    const raw = JSON.stringify({ text });
    serve(() => json({ response: { text }, response_raw: raw }));

    const result = await runPlayground(request);
    expect(result.response).toEqual({ text });
    expect(result.response_raw).toBe(raw);
  });

  it('preserves exact digits in structured output', async () => {
    const raw = '{"count":9007199254740993}';
    serve(
      () =>
        new Response(`{"output_text":${JSON.stringify(raw)},"structured_output":${raw},"latency_ms":1}`, {
          headers: { 'Content-Type': 'application/json' }
        })
    );

    const result = await runPlayground(request);
    expect(result.output_text).toBe(raw);
    expect(JSON.stringify(result.structured_output)).toBe(raw);
    expect(result.latency_ms).toBe(1);
  });

  it('decodes fragmented streamed frames, completion and error events', async () => {
    const payload = new TextEncoder().encode(
      'event: frame\ndata: {"data":"héllo"}\n\n' +
        'event: frame\ndata: {"data":\ndata: "next"}\n\n' +
        'event: frame\ndata: {bad json}\n\n' +
        'event: unknown\ndata: {}\n\n' +
        'event: done\ndata: {"id":"result","model":"route-a"}\n\n' +
        'event: error\ndata: {"code":"unavailable","message":"Try again","status":503}\n\n'
    );
    const split = payload.indexOf(0xc3) + 1;
    const fragments = [payload.slice(0, split), payload.slice(split)];
    const controller = new AbortController();
    const handlers = createStreamHandlers();
    serve(async (received) => {
      route(received, 'POST', '/api/v1/playground/stream');
      expect(received.cache).toBe('no-store');
      expect(received.headers.get('cache-control')).toBe('no-store');
      expect(await received.json()).toEqual(request);
      controller.abort();
      expect(received.signal.aborted).toBe(true);
      return new Response(
        new ReadableStream({
          start(stream) {
            fragments.forEach((fragment) => stream.enqueue(fragment));
            stream.close();
          }
        }),
        { headers: { 'Content-Type': 'text/event-stream' } }
      );
    });

    await streamPlayground(request, handlers, controller.signal);

    expect(handlers.frame.mock.calls).toEqual([['héllo'], ['next']]);
    expect(handlers.done).toHaveBeenCalledExactlyOnceWith({ id: 'result', model: 'route-a' });
    expect(handlers.error).toHaveBeenCalledExactlyOnceWith({ code: 'unavailable', message: 'Try again', status: 503 });
  });

  it('dispatches tool_call, tool_result, and tool_executions in done events', async () => {
    const toolCall = {
      turn: 1,
      tool_call_id: 'call-1',
      tool_name: 'lookup_ticket',
      arguments: '{"id":"123"}',
      valid: true,
      executed: false,
      status: 'validated' as const,
      source_kind: 'toolset' as const,
      source_name: 'Support tools',
      classification: 'read_only',
      latency_ms: 0
    };
    const toolResult = {
      ...toolCall,
      executed: true,
      status: 'executed' as const,
      output: '{"status":"open"}',
      latency_ms: 14
    };
    const payload = new TextEncoder().encode(
      `event: tool_call\ndata: ${JSON.stringify(toolCall)}\n\n` +
        `event: tool_result\ndata: ${JSON.stringify(toolResult)}\n\n` +
        `event: done\ndata: ${JSON.stringify({ id: 'res-1', model: 'route-a', tool_executions: [toolResult] })}\n\n`
    );
    const handlers = { ...createStreamHandlers(), toolCall: vi.fn(), toolResult: vi.fn() };
    serve(
      () =>
        new Response(
          new ReadableStream({
            start(stream) {
              stream.enqueue(payload);
              stream.close();
            }
          }),
          { headers: { 'Content-Type': 'text/event-stream' } }
        )
    );

    await streamPlayground(request, handlers, new AbortController().signal);

    expect(handlers.toolCall).toHaveBeenCalledExactlyOnceWith(toolCall);
    expect(handlers.toolResult).toHaveBeenCalledExactlyOnceWith(toolResult);
    expect(handlers.done).toHaveBeenCalledExactlyOnceWith({
      id: 'res-1',
      model: 'route-a',
      tool_executions: [toolResult]
    });
  });

  it('reports a rejected stream without dispatching events', async () => {
    const handlers = createStreamHandlers();
    serve((received) => {
      route(received, 'POST', '/api/v1/playground/stream');
      return json({ title: 'Unavailable', status: 503 }, 503);
    });

    await expect(streamPlayground(request, handlers, new AbortController().signal)).rejects.toMatchObject({
      problem: { status: 503 }
    });
    expect(handlers.frame).not.toHaveBeenCalled();
    expect(handlers.done).not.toHaveBeenCalled();
    expect(handlers.error).not.toHaveBeenCalled();
  });
});
