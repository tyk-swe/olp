import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';

type Schemas = components['schemas'];

export type RoutingDecision = Schemas['RoutingDecision'];
export type RoutingPreferences = Schemas['RoutingPreferences'];
export type RoutingSimulationInput = {
  route: string;
  surface: Schemas['Surface'];
  mode: Schemas['TransportMode'];
  preferences?: RoutingPreferences;
  /** Overrides the counted estimate and the reply bound the request names. */
  estimatedInputTokens?: number | null;
  maxOutputTokensOverride?: number | null;
};

/**
 * Explains routing against the published runtime without spending a provider
 * call, which is what separates this from the playground. The endpoint accepts
 * OLP's canonical operation envelope rather than a console request shape, and
 * the generated contract types that field as an open object, so the envelope is
 * assembled here and nowhere else, and `api.test.ts` pins its shape. The
 * envelope is a generation request because that is what the playground
 * composes; a route that serves only another operation will report no
 * eligible attempt.
 */
export async function simulateRouting(input: RoutingSimulationInput, signal?: AbortSignal): Promise<RoutingDecision[]> {
  const operation: Schemas['SimulationRequest']['operation'] = {
    operation: 'generation',
    request: {
      route: input.route,
      messages: [{ role: 'user', content: [{ type: 'text', text: 'Hello' }] }],
      parameters: { stream: false },
      tools: []
    }
  };
  return unwrap(
    await apiClient.POST('/api/v1/routing/simulate', {
      body: {
        operation,
        surface: input.surface,
        mode: input.mode,
        preferences: input.preferences,
        api_key_id: null,
        seed: '',
        estimated_input_tokens: input.estimatedInputTokens ?? null,
        max_output_tokens: input.maxOutputTokensOverride ?? null
      },
      signal
    })
  );
}
