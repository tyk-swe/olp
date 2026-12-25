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

it('renders attempt titles as h3 headings without skipping heading levels', () => {
  const target = document.createElement('div');
  const component = mount(RoutingDecisions, {
    target,
    props: {
      rows: decisionRows([
        {
          ...decision,
          context_window: {
            input_breakdown: {
              instructions: 10,
              conversation: 20,
              tool_schemas: 0,
              tool_calls_results: 0,
              media: 0,
              unclassified: 0
            },
            remaining_tokens: 100,
            retained_context_unknown: false
          },
          interaction: {
            status: 'admitted',
            fidelity: 'strict',
            evidence: [],
            effective_request: {
              fields: [{ field: 'temperature', kind: 'number', origin: 'request', redacted: false, value_json: '0.2' }],
              structure: [],
              omitted_turns: 0,
              redacted_native_fields: 0
            }
          }
        }
      ])
    }
  });
  onTestFinished(() => unmount(component));

  const headings = [...target.querySelectorAll('h1, h2, h3, h4, h5, h6')];
  expect(headings.map((heading) => heading.tagName)).toEqual(['H3', 'H4', 'H5', 'H4']);
  expect(headings[0]?.textContent?.trim()).toContain('Attempt 1');

  const routingSection = target.querySelector('section.routing-decisions[aria-label="Routing explanation"]');
  expect(routingSection).not.toBeNull();
  expect(target.querySelector('div.routing-decisions')).toBeNull();

  const inspection = target.querySelector('section.inspection[aria-label="Effective interaction plan"]');
  expect(inspection).not.toBeNull();
  expect(target.querySelector('div.inspection')).toBeNull();

  const table = target.querySelector('table');
  expect(table?.querySelector('caption.sr-only')?.textContent).toBe('Effective native fields');
  expect([...(table?.querySelectorAll('thead th') ?? [])].every((th) => th.getAttribute('scope') === 'col')).toBe(true);
});

function preview(row: typeof decision): HTMLElement {
  const target = document.createElement('div');
  const component = mount(RoutingDecisions, { target, props: { rows: decisionRows([row]) } });
  onTestFinished(() => unmount(component));
  const panel = target.querySelector<HTMLElement>('section[aria-label="Context window"]');
  if (!panel) throw new Error('Missing context window preview');
  return panel;
}
