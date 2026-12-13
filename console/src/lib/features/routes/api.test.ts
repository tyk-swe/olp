import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { simulateRouting } from '#lib/domain/routes/simulation.js';

describe('route management API', () => {
  it('sends generation context and cancellation to the routing simulator', async () => {
    const controller = new AbortController();
    serve(async (request) => {
      route(request, 'POST', '/api/v1/routing/simulate');
      expect(await request.json()).toEqual({
        operation: {
          operation: 'generation',
          request: {
            route: 'summarize',
            messages: [{ role: 'user', content: [{ type: 'text', text: 'Hello' }] }],
            parameters: { stream: false },
            tools: []
          }
        },
        surface: 'openai',
        mode: 'unary',
        api_key_id: null,
        seed: '',
        estimated_input_tokens: 10,
        max_output_tokens: 200
      });
      controller.abort();
      expect(request.signal.aborted).toBe(true);
      return json([]);
    });
    await expect(
      simulateRouting(
        {
          route: 'summarize',
          surface: 'openai',
          mode: 'unary',
          estimatedInputTokens: 10,
          maxOutputTokensOverride: 200
        },
        controller.signal
      )
    ).resolves.toEqual([]);
  });
});
