import type { components } from '#lib/management/schema.js';
import type { RouteTemplate } from '#lib/features/routes/templates/templateApi.js';

export function routeTemplate(overrides: Partial<RouteTemplate> = {}): RouteTemplate {
  return {
    id: 'template',
    etag: 'version',
    name: 'stored',
    project_id: null,
    provider_selector: 'vendor:fixture',
    model_filter: '*',
    slug_pattern: '{model}',
    overall_timeout_ms: 60000,
    max_attempts: 2,
    fidelity: { mode: 'strict' },
    routing_policy: null,
    auto_publish: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides
  };
}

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
