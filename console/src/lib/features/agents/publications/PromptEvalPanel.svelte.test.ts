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
