import { expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { ToolCall } from './activityApi.js';
import ExposurePage from './ExposurePage.svelte';
import ToolCallsPage from './ToolCallsPage.svelte';

it.each([
  {
    name: 'tool calls',
    path: '/api/v1/mcp-tool-calls',
    mount: () => mountWithState(ToolCallsPage, {}, { attach: true })
  },
  {
    name: 'provisional exposure',
    path: '/api/v1/execution-debits',
    mount: () => mountWithState(ExposurePage, {}, { attach: true })
  }
])('filters $name by an API key UUID', async ({ path, mount }) => {
  const requestedKey = vi.fn();
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === path) requestedKey(url.searchParams.get('api_key_id'));
    return json({ items: [] });
  });
  const { target } = mount();
  const key = crypto.randomUUID();

  setFieldValue(findControl(target, 'API key UUID (optional)'), key);
  clickButton(target, 'Filter');

  await eventually(() => expect(requestedKey).toHaveBeenLastCalledWith(key));
});

it('populates project filter from project memberships without calling owner-only projects endpoint', async () => {
  const requests = vi.fn<(path: string) => void>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      requests(path);
      if (path === '/api/v1/projects') return problem(403, 'Forbidden');
      if (path === '/api/v1/project-memberships')
        return json({ items: [{ id: 'proj-1', name: 'Alpha project', role: 'member' }] });
      return json({ items: [] });
    },
    ['read']
  );
  const { target } = mountWithState(ToolCallsPage, {}, { attach: true });

  await eventually(() => expect(target.querySelector('option[value="proj-1"]')?.textContent).toBe('Alpha project'));
  expect(requests).not.toHaveBeenCalledWith('/api/v1/projects');
});

it('distinguishes automatic unpriced usage from free and operator-observed amounts', async () => {
  const unpriced: Partial<ToolCall> = {
    status: 'succeeded',
    debit_state: 'settled',
    pricing_state: 'unpriced',
    unit_price: null,
    observed_cost: '0',
    observed_charge: '0',
    remaining_cost: '0',
    remaining_charge: '0',
    guardrail_decisions: [],
    identity_decisions: []
  };
  const amount = '1.234567890123';
  const cases: [Partial<ToolCall>, string][] = [
    [{ observed_cost: '0.000000000000', observed_charge: '0.000000000000' }, 'Unknown (unpriced)'],
    [{}, 'Unknown (unpriced)'],
    [{ pricing_state: 'free', unit_price: '0' }, '0 / 0'],
    [
      { pricing_state: 'priced', unit_price: amount, observed_cost: amount, observed_charge: amount },
      `${amount} / ${amount}`
    ],
    [{ status: 'settled', observed_cost: '2', observed_charge: '3' }, '2 / 3'],
    [{ status: 'settled' }, '0 / 0'],
    [{ observed_cost: '0.000000000001' }, '0.000000000001 / 0'],
    [{ observed_charge: '0.000000000001' }, '0 / 0.000000000001'],
    [{ status: 'refused_unpriced', debit_state: 'released' }, '0 / 0']
  ];
  const items = cases.map(([call], index) => ({ ...unpriced, id: String(index), ...call }));
  serve(routes({ 'GET /api/v1/mcp-tool-calls': { items } }), ['read']);
  const { target } = mountWithState(ToolCallsPage);
  const cells = () => target.querySelectorAll('[aria-label="Observed cost and charge"]');
  await eventually(() => expect(cells()).toHaveLength(items.length));
  expect([...cells()].map((cell) => cell.textContent?.trim())).toEqual(cases.map(([, expected]) => expected));
  expect(target.querySelector('[aria-label="Unresolved cost and charge"]')?.textContent?.trim()).toBe('0 / 0');
});
