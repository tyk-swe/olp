import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, submitForm } from '#test/mount.js';
import { SECTION_COPY } from '#lib/copy/glossary.js';
import DelegationsPage from '#lib/features/agents/activity/DelegationsPage.svelte';
import ExposurePage from '#lib/features/agents/activity/ExposurePage.svelte';
import InvestigationsPage from '#lib/features/agents/investigations/InvestigationsPage.svelte';
import RunsPage from '#lib/features/agents/activity/RunsPage.svelte';
import TasksPage from '#lib/features/agents/activity/TasksPage.svelte';
import ToolCallsPage from '#lib/features/agents/activity/ToolCallsPage.svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/activity') } }));

const at = '2026-01-01T00:00:00Z';
const owned = { project_id: 'project', api_key_id: 'key', created_at: at };
const amounts = { observed_cost: '0', observed_charge: '0', remaining_cost: '0', remaining_charge: '0' };

const filteredLists = [
  {
    name: 'runs',
    path: '/api/v1/agent-runs',
    mount: () => mountWithState(RunsPage),
    row: (id: string) => ({ ...owned, id })
  },
  {
    name: 'tasks',
    path: '/api/v1/a2a-tasks',
    mount: () => mountWithState(TasksPage),
    row: (id: string) => ({ ...owned, id, state: 'completed' })
  },
  {
    name: 'investigations',
    path: '/api/v1/investigations',
    mount: () => mountWithState(InvestigationsPage),
    row: (id: string) => ({ ...owned, id, summary: id })
  },
  {
    name: 'delegations',
    path: '/api/v1/agent-delegations',
    mount: () => mountWithState(DelegationsPage),
    row: (id: string) => ({
      ...owned,
      id,
      agent_id: 'agent',
      budget: { daily: { accrued: '0' }, monthly: { accrued: '0' } },
      expires_at: at
    })
  },
  {
    name: 'tool calls',
    path: '/api/v1/mcp-tool-calls',
    mount: () => mountWithState(ToolCallsPage),
    row: (id: string) => ({
      ...owned,
      ...amounts,
      id,
      status: 'settled',
      debit_state: 'settled',
      identity_decisions: [],
      guardrail_decisions: [],
      started_at: at
    })
  },
  {
    name: 'provisional exposure',
    path: '/api/v1/execution-debits',
    mount: () => mountWithState(ExposurePage),
    row: (id: string) => ({ ...owned, ...amounts, id, state: 'provisional' })
  }
];

function openList({ path, row, mount }: (typeof filteredLists)[number]) {
  const pageResponse = (cursor: string | null) =>
    json({ items: [row(`item-${cursor ?? '1'}`)], next_cursor: String(Number(cursor ?? '1') + 1) });
  const respond = vi.fn((cursor: string | null): Response | Promise<Response> => pageResponse(cursor));
  serve(
    routes({
      [`GET ${path}`]: (request) => respond(new URL(request.url).searchParams.get('cursor')),
      'GET /api/v1/agent-runs/run': { ...owned, steps: [], approvals: [] }
    })
  );
  const { target } = mount();
  const shows = (text: string) => eventually(() => expect(target.textContent).toContain(text));
  const next = async (item: string) => {
    await eventually(() => expect(findButton(target, 'Next')?.disabled).toBe(false));
    clickButton(target, 'Next');
    await shows(item);
  };
  return { target, respond, pageResponse, shows, next };
}

describe('agent list pages', () => {
  it.each(filteredLists)('returns $name to the first page when the filter is applied', async (list) => {
    const { target, respond, shows, next } = openList(list);

    await next('item-2');
    submitForm(target);

    await eventually(() => expect(respond).toHaveBeenLastCalledWith(null));
    await shows('item-1');
    expect(target.textContent).toContain('Page 1');
    expect(findButton(target, 'Previous')?.disabled).toBe(true);
  });

  it('renders plain spend labels on ExposurePage without debit, provisional, or Dispatch jargon', async () => {
    serve(routes({ 'GET /api/v1/execution-debits': { items: [], next_cursor: null } }));
    const { target } = mountWithState(ExposurePage);

    await eventually(() => {
      expect(target.textContent).toContain(SECTION_COPY.pendingAgentSpend.emptyTitle);
      expect(target.textContent).toContain(SECTION_COPY.pendingAgentSpend.emptyText);
    });
    expect(target.textContent?.toLowerCase()).not.toContain('debit');
    expect(target.textContent?.toLowerCase()).not.toContain('provisional');
    expect(target.textContent).not.toContain('Dispatch');
  });
});
