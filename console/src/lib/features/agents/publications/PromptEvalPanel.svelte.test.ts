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

it('labels evaluation runs with dataset name, timestamp, revision labels, and copyable truncated IDs', async () => {
  const runAId = '1a2b3c4d-0000-4000-8000-000000000001';
  const runBId = '9f8e7d6c-0000-4000-8000-000000000002';
  const revProdId = '5e6f7a8b-0000-4000-8000-000000000003';
  const revStagingId = '7c8d9e0f-0000-4000-8000-000000000004';

  const runA = {
    id: runAId,
    dataset_id: 'ds-support',
    revision_id: revProdId,
    route_slug: 'support',
    status: 'completed',
    total_items: 10,
    passed_items: 9,
    estimated_cost_usd: 0.0123,
    mean_latency_ms: 140,
    created_at: '2026-12-27T12:00:00Z',
    results: []
  };
  const runB = {
    id: runBId,
    dataset_id: 'ds-support',
    revision_id: revStagingId,
    route_slug: 'support',
    status: 'completed',
    total_items: 10,
    passed_items: 10,
    estimated_cost_usd: 0.0156,
    mean_latency_ms: 120,
    created_at: '2026-12-27T13:00:00Z',
    results: []
  };

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'ds-support', name: 'Support QA', item_count: 10 }] },
      'GET /api/v1/evals/runs': { items: [runA, runB] },
      [`GET /api/v1/evals/runs/${runAId}`]: runA,
      [`GET /api/v1/evals/runs/${runBId}`]: runB
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    {
      publication: {
        id: 'prompt',
        revision_id: revProdId,
        project_id: 'project',
        kind: 'prompt',
        name: 'Support',
        retired: false,
        etag: 'etag',
        draft: { name: 'Support', project_id: 'project' }
      },
      revisions: [
        {
          id: revProdId,
          publication_id: 'prompt',
          digest: 'a'.repeat(64),
          created_at: '2026-12-26T10:00:00Z',
          created_by: 'author',
          current: true,
          labels: ['production']
        },
        {
          id: revStagingId,
          publication_id: 'prompt',
          digest: 'b'.repeat(64),
          created_at: '2026-12-25T10:00:00Z',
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
  expect(rows[0].textContent).toContain('Support QA');
  expect(rows[0].textContent).toContain('current, production');
  expect(rows[0].textContent).toContain('1a2b3c4d');
  expect(rows[0].textContent).toContain('5e6f7a8b');

  clickButton(rows[0], 'Inspect');
  clickButton(rows[1], 'Compare');

  await eventually(() => {
    const comparison = target.querySelector('[data-testid="eval-run-comparison"]');
    const detail = target.querySelector('[data-testid="eval-run-detail"]');
    expect(comparison?.textContent).toContain('Support QA');
    expect(comparison?.textContent).toContain('current, production');
    expect(comparison?.textContent).toContain('staging');
    expect(comparison?.textContent).toContain('1a2b3c4d');
    expect(comparison?.textContent).toContain('9f8e7d6c');
    expect(detail?.textContent).toContain('Support QA');
    expect(detail?.textContent).toContain('current, production');
    expect(detail?.textContent).toContain('1a2b3c4d');
    expect(detail?.textContent).toContain('5e6f7a8b');
  });
});
