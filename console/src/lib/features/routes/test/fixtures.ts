import type { components } from '#lib/management/schema.js';

export function routingDecision(
  overrides: Partial<components['schemas']['RoutingDecision']> = {}
): components['schemas']['RoutingDecision'] {
  return {
    target_id: 'target-a',
    provider_id: 'provider-a',
    upstream_model: 'model-a',
    eligible: true,
    priority: 2,
    strategy: 'latency',
    attempt: 2,
    credential_slot_id: 'slot-a',
    estimated_input_tokens: 1200,
    estimate_provenance: 'tokenizer',
    model_family: 'family-a',
    estimated_cost: { minimum: '0.001', maximum: '0.01', currency: 'USD' },
    context_length: 1400,
    requested_output_tokens: 256,
    context_window: {
      input_breakdown: {
        instructions: 10,
        conversation: 50,
        tool_schemas: 1100,
        tool_calls_results: 30,
        media: 0,
        unclassified: 10
      },
      remaining_tokens: -56,
      retained_context_unknown: false
    },
    ...overrides
  };
}
