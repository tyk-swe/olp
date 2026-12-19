import { describe, expect, it } from 'vitest';
import { adaptiveNotes, decisionRows, describeEstimate } from './routingExplanation.js';
import { routingDecision } from '#lib/features/routes/test/fixtures.js';

const decision = routingDecision();

describe('routing explanations', () => {
  it('identifies adaptive routing choices and shows zero headroom', () => {
    expect(adaptiveNotes(decision)).toEqual([]);
    expect(adaptiveNotes({ ...decision, shadow: true, selector: 'region', unhealthy: true, headroom: 0 })).toEqual([
      'Shadow target: mirrors, never serves',
      'Chosen by selector region',
      'Unhealthy across the fleet, so ordered last',
      '0% capacity headroom'
    ]);
    expect(adaptiveNotes({ ...decision, headroom: 0.456 })).toEqual(['46% capacity headroom']);
    expect(decisionRows([{ ...decision, strategy: 'bounded_cost', max_cost: '0.025' }])[0]).toMatchObject({
      maxCost: '0.025'
    });
    expect(decisionRows([decision])[0]).toMatchObject({ maxCost: null });
  });

  it('does not invent an estimate or its provenance', () => {
    expect(describeEstimate({ ...decision, estimated_input_tokens: null })).toBeNull();
    expect(
      describeEstimate({ ...decision, estimated_input_tokens: 0, estimate_provenance: null, model_family: null })
    ).toBe('0 input tokens');
  });

  it('uses known provider names and retains each decision detail', () => {
    const [row] = decisionRows([decision], new Map([['provider-a', 'Provider A']]));
    expect(row).toMatchObject({
      key: 'target-a:slot-a',
      title: 'Provider A · model-a',
      providerLabel: 'Provider A',
      attempt: 2,
      eligible: true,
      priority: 2,
      strategy: 'latency',
      credentialSlotId: 'slot-a',
      estimate: '1,200 input tokens · exact count · family-a',
      estimatedCost: decision.estimated_cost
    });
    expect(decisionRows([{ ...decision, credential_slot_id: null }])[0]).toMatchObject({
      key: 'target-a:connection',
      title: 'provider-a · model-a',
      providerLabel: 'provider-a'
    });
  });
});
