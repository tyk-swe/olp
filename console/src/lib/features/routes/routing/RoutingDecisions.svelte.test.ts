import { mount, unmount } from 'svelte';
import { expect, it, onTestFinished } from 'vitest';
import RoutingDecisions from './RoutingDecisions.svelte';
import { decisionRows } from './routingExplanation.js';
import { routingDecision } from '#lib/features/routes/test/fixtures.js';

const decision = routingDecision({
  target_id: 'target',
  provider_id: 'provider',
  upstream_model: 'fixture-model',
  attempt: 1,
  priority: 1,
  strategy: 'weighted',
  estimate_provenance: 'calibrated'
});

it('does not display an unknown limit or unmeasured context as zero', () => {
  const panel = preview({
    ...decision,
    context_length: null,
    context_window: { input_breakdown: null, remaining_tokens: null, retained_context_unknown: true },
    requested_output_tokens: null,
    estimate_provenance: null
  });
  const value = (label: string) =>
    [...panel.querySelectorAll('dt')]
      .find((term) => term.textContent === label)
      ?.nextElementSibling?.textContent?.trim();
  expect(value('Model limit')).toBe('Unknown');
  expect(value('Headroom after input')).toBe('Unknown');
  expect(value('Output reservation')).toBe('No bound applied');
  expect(value('Provider-held context')).toContain('Unknown');
  expect(value('Estimated input')).toContain('caller estimate');
});

function preview(row: typeof decision): HTMLElement {
  const target = document.createElement('div');
  const component = mount(RoutingDecisions, { target, props: { rows: decisionRows([row]) } });
  onTestFinished(() => unmount(component));
  const panel = target.querySelector<HTMLElement>('section[aria-label="Context window"]');
  if (!panel) throw new Error('Missing context window preview');
  return panel;
}
