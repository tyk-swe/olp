import type { components } from '#lib/management/schema.js';
import { formatInteger } from '#lib/format.js';

type Schemas = components['schemas'];
type RoutingDecision = Schemas['RoutingDecision'];
type SimulationTarget = Schemas['RouteSimulationResponse']['targets'][number];

export type ExplanationRow = {
  key: string;
  title: string;
  attempt: number | null;
  eligible: boolean;
  reason: string | null;
  priority: number | null;
  vendorId: string | null;
  strategy: string | null;
  providerLabel: string;
  credentialSlotId: string | null;
  price: RoutingDecision['price'];
  performance: RoutingDecision['performance'];
  metadataObservedAt: string | null;
  estimate: string | null;
  contextWindow: RoutingDecision['context_window'];
  contextLimit: number | null;
  contextOutput: number | null;
  estimatedCost: RoutingDecision['estimated_cost'];
  maxCost: string | null | undefined;
  interaction: RoutingDecision['interaction'];
  incompatibility: RoutingDecision['incompatibility'];
  notes: string[];
};

export function adaptiveNotes(decision: RoutingDecision): string[] {
  const notes: string[] = [];
  if (decision.shadow) notes.push('Shadow target: mirrors, never serves');
  if (decision.selector) notes.push(`Chosen by selector ${decision.selector}`);
  if (decision.unhealthy)
    notes.push('Unhealthy across the fleet, so ordered last');
  if (decision.headroom != null)
    notes.push(`${Math.round(decision.headroom * 100)}% capacity headroom`);
  if (decision.bounded_cost_fallback_reason)
    notes.push(
      `${boundedCostFallbackLabels[decision.bounded_cost_fallback_reason]}, so ordered by weight`
    );
  return notes;
}

const boundedCostFallbackLabels: Record<
  NonNullable<RoutingDecision['bounded_cost_fallback_reason']>,
  string
> = {
  operation_not_generation: 'Bounded cost ordering applies to generation only',
  insufficient_cost_bounds:
    'Fewer than two targets in this tier have a cost bound',
  cost_bound_unknown: 'No cost bound for this request'
};

const provenanceLabels: Record<string, string> = {
  tokenizer: 'exact count',
  calibrated: 'calibrated count',
  heuristic: 'four characters per token'
};

export function describeEstimate(decision: RoutingDecision): string | null {
  const tokens = decision.estimated_input_tokens;
  if (tokens === null || tokens === undefined) return null;
  const how = decision.estimate_provenance
    ? (provenanceLabels[decision.estimate_provenance] ??
      decision.estimate_provenance)
    : null;
  return [`${formatInteger(tokens)} input tokens`, how, decision.model_family]
    .filter(Boolean)
    .join(' · ');
}

export function inputBreakdownRows(input: Schemas['RouteInputTokenBreakdown']) {
  return [
    { label: 'Instructions', tokens: input.instructions },
    { label: 'Conversation', tokens: input.conversation },
    { label: 'Tool schemas', tokens: input.tool_schemas },
    { label: 'Tool calls and results', tokens: input.tool_calls_results },
    { label: 'Media', tokens: input.media },
    { label: 'Unclassified', tokens: input.unclassified }
  ].toSorted((a, b) => b.tokens - a.tokens);
}

function decisionRow(
  decision: RoutingDecision,
  title: string,
  providerLabel: string
): ExplanationRow {
  return {
    key: `${decision.target_id}:${decision.credential_slot_id ?? 'connection'}`,
    title,
    attempt: decision.attempt ?? null,
    eligible: decision.eligible,
    reason: decision.reason ?? null,
    priority: decision.priority,
    vendorId: decision.vendor_id ?? null,
    strategy: decision.strategy,
    providerLabel,
    credentialSlotId: decision.credential_slot_id ?? null,
    price: decision.price,
    performance: decision.performance,
    metadataObservedAt: decision.metadata_observed_at ?? null,
    estimate: describeEstimate(decision),
    contextWindow: decision.context_window,
    contextLimit: decision.context_length ?? null,
    contextOutput: decision.requested_output_tokens ?? null,
    estimatedCost: decision.estimated_cost,
    maxCost: decision.max_cost ?? null,
    interaction: decision.interaction,
    incompatibility: decision.incompatibility,
    notes: adaptiveNotes(decision)
  };
}

export function decisionRows(
  decisions: RoutingDecision[],
  providerNames?: Map<string, string>
): ExplanationRow[] {
  return decisions.map((decision) => {
    const name = providerNames?.get(decision.provider_id);
    return decisionRow(
      decision,
      `${name ?? decision.provider_id} · ${decision.upstream_model}`,
      name ?? decision.provider_id
    );
  });
}

export function simulationRows(targets: SimulationTarget[]): ExplanationRow[] {
  return targets.map((target) => {
    const title = `${target.provider_name} · ${target.provider_model}`;
    if (target.decision) {
      return {
        ...decisionRow(target.decision, title, target.provider_name),
        attempt: target.attempt ?? target.decision.attempt ?? null,
        eligible: target.eligible,
        reason: target.reason ?? target.decision.reason ?? null,
        priority: target.priority
      };
    }
    return {
      key: `${target.target_id}:connection`,
      title,
      attempt: target.attempt ?? null,
      eligible: target.eligible,
      reason: target.reason ?? null,
      priority: target.priority,
      vendorId: null,
      strategy: null,
      providerLabel: target.provider_name,
      credentialSlotId: null,
      price: null,
      performance: null,
      metadataObservedAt: null,
      estimate: null,
      contextWindow: undefined,
      contextLimit: null,
      contextOutput: null,
      estimatedCost: null,
      maxCost: undefined,
      interaction: undefined,
      incompatibility: undefined,
      notes: []
    };
  });
}

export function orderedRows(rows: ExplanationRow[]): ExplanationRow[] {
  return [...rows].sort(
    (a, b) => (a.attempt ?? Infinity) - (b.attempt ?? Infinity)
  );
}
