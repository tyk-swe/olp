import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import PromptEvalPanel from './PromptEvalPanel.svelte';

it('submits the JSON schema and positive cost cap only to a route in the prompt project', async () => {
  const requests: unknown[] = [];
  serve(
    routes({
      'GET /api/v1/routes': {
        items: [
          { slug: 'unassigned', state: 'active', project_id: null },
          { slug: 'elsewhere', state: 'active', project_id: 'other' },
          { slug: 'support', state: 'active', project_id: 'project' }
        ]
      },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'POST /api/v1/evals/runs': async (request) => {
        requests.push(await request.json());
        return { id: 'run', revision_id: 'revision', status: 'queued', estimated_cost_usd: 0 };
      },
      'GET /api/v1/evals/runs/run': {
        id: 'run',
        revision_id: 'revision',
        status: 'queued',
        estimated_cost_usd: 0,
        results: []
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    PromptEvalPanel,
    {
      publication: {
        id: 'prompt',
        revision_id: 'revision',
        project_id: 'project',
        kind: 'prompt',
        name: 'Support',
        retired: false,
        etag: 'etag',
        draft: { name: 'Support', project_id: 'project' }
      },
      revisions: [
        {
          id: 'revision',
          publication_id: 'prompt',
          digest: 'a'.repeat(64),
          created_at: '2026-12-26T10:00:00Z',
          created_by: 'author',
          current: true,
          labels: []
        }
      ],
      canManage: true
    },
    { attach: true }
  );
  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));
  const route = findControl(target, 'Route', HTMLSelectElement);
  expect([...route.options].map((item) => item.value)).toEqual(['', 'support']);
  const cost = findControl(target, 'Max cost (USD)');
  setFieldValue(cost, '0');
  clickButton(target, 'Run evaluation');
  expect(target.textContent).toContain('Max cost must be a positive number.');
  setFieldValue(cost, '0.25');
  setFieldValue(target.querySelector<HTMLSelectElement>('[aria-label="Grader 1 type"]')!, 'json_schema');
  clickButton(target, 'Run evaluation');
  expect(target.textContent).toContain('Enter a JSON schema object');
  expect(requests).toHaveLength(0);
  setFieldValue(target.querySelector<HTMLTextAreaElement>('[aria-label="Grader 1 JSON schema"]')!, '{"type":"object"}');
  clickButton(target, 'Run evaluation');
  await eventually(() => expect(target.textContent).toContain('No item results recorded yet.'));
  expect(requests).toEqual([
    expect.objectContaining({
      prompt_id: 'prompt',
      revision_id: 'revision',
      route_slug: 'support',
      dataset_id: 'cases',
      max_cost_usd: 0.25,
      graders: [expect.objectContaining({ type: 'json_schema', schema: { type: 'object' } })]
    })
  ]);
});

it('labels eval runs with dataset name, creation timestamp, revision context, and copyable IDs', async () => {
  const runA = {
    id: '11111111-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
    dataset_id: 'ds-support',
    revision_id: 'rev-aaaa-1111-2222',
    route_slug: 'support',
    status: 'completed',
    total_items: 10,
    passed_items: 9,
    estimated_cost_usd: 0.0123,
    mean_latency_ms: 420,
    created_at: '2026-12-27T10:15:00Z'
  };
  const runB = {
    id: '22222222-bbbb-4bbb-8bbb-bbbbbbbbbbbb',
    dataset_id: 'ds-support',
    revision_id: 'rev-bbbb-3333-4444',
    route_slug: 'support',
    status: 'completed',
    total_items: 10,
    passed_items: 7,
    estimated_cost_usd: 0.0156,
    mean_latency_ms: 510,
    created_at: '2026-12-26T09:00:00Z'
  };
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'ds-support', name: 'Support Golden Set', item_count: 10 }] },
      'GET /api/v1/evals/runs': { items: [runA, runB] },
      'GET /api/v1/evals/runs/*': (_req, [id]) => (id === runA.id ? { ...runA, results: [] } : { ...runB, results: [] })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    {
      publication: {
        id: 'prompt',
        revision_id: runA.revision_id,
        project_id: 'project',
        kind: 'prompt',
        name: 'Support',
        retired: false,
        etag: 'etag',
        draft: { name: 'Support', project_id: 'project' }
      },
      revisions: [
        {
          id: runA.revision_id,
          publication_id: 'prompt',
          digest: 'a'.repeat(64),
          created_at: '2026-12-27T08:00:00Z',
          created_by: 'author',
          current: true,
          labels: ['production']
        },
        {
          id: runB.revision_id,
          publication_id: 'prompt',
          digest: 'b'.repeat(64),
          created_at: '2026-12-26T08:00:00Z',
          created_by: 'author',
          current: false,
          labels: ['staging']
        }
      ],
      canManage: true
    },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));
  const rows = target.querySelectorAll('tbody tr');
  expect(rows[0].textContent).toContain('Support Golden Set');
  expect(rows[0].textContent).toContain('current, production');
  expect(rows[0].textContent).toContain('11111111');
  expect(rows[0].textContent).toContain('rev-aaaa');
  expect(rows[0].textContent).toMatch(/Dec 27, 2026/);

  findButton(rows[0], 'Inspect')?.click();
  findButton(rows[1], 'Compare')?.click();

  await eventually(() => {
    const comparison = target.querySelector('[data-testid="eval-run-comparison"]');
    expect(comparison?.textContent).toContain('Support Golden Set');
    expect(comparison?.textContent).toContain('current, production');
    expect(comparison?.textContent).toContain('staging');
    expect(comparison?.textContent).toContain('11111111');
    expect(comparison?.textContent).toContain('22222222');

    const detail = target.querySelector('[data-testid="eval-run-detail"]');
    expect(detail?.textContent).toContain('Support Golden Set');
    expect(detail?.textContent).toContain('current, production');
    expect(detail?.textContent).toContain('11111111');
    expect(detail?.textContent).toMatch(/Dec 27, 2026/);
  });
});
