import { expect, it } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import PromptEvalPanel from './PromptEvalPanel.svelte';

const basePublication = {
  id: 'prompt',
  revision_id: 'revision',
  project_id: 'project',
  kind: 'prompt' as const,
  name: 'Support',
  retired: false,
  etag: 'etag',
  draft: { name: 'Support', project_id: 'project' }
};

const baseRevisions = [
  {
    id: 'revision',
    publication_id: 'prompt',
    digest: 'a'.repeat(64),
    created_at: '2026-12-26T10:00:00Z',
    created_by: 'author',
    current: true,
    labels: []
  }
];

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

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
    { publication: basePublication, revisions: baseRevisions, canManage: true },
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

it('renders QueryError with a working Retry button when the routes query fails', async () => {
  let routeAttempts = 0;
  serve(
    routes({
      'GET /api/v1/routes': () => {
        routeAttempts += 1;
        if (routeAttempts === 1) {
          return problem(503, 'Routes unavailable');
        }
        return { items: [{ slug: 'support', state: 'active', project_id: 'project' }] };
      },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: baseRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('Failed to load active routes'));
  expect(findButton(target, 'Run evaluation')?.disabled).toBe(true);

  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));
  const route = findControl(target, 'Route', HTMLSelectElement);
  expect([...route.options].map((item) => item.value)).toEqual(['', 'support']);
});

it('synchronizes dataset item counts in the selector when adding and deleting test cases', async () => {
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'GET /api/v1/evals/datasets/cases/items': {
        items: [{ id: 'item-1', input: 'Hello', variables: {}, expected_output: 'Hi' }]
      },
      'POST /api/v1/evals/datasets/cases/items': {
        id: 'item-2',
        input: 'Bye',
        variables: {},
        expected_output: 'Goodbye'
      },
      'DELETE /api/v1/evals/datasets/cases/items/item-2': () => undefined
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: baseRevisions, canManage: true },
    { attach: true }
  );

  const datasetSelect = target.querySelector<HTMLSelectElement>('[aria-label="Evaluation dataset"]')!;
  await eventually(() => expect(datasetSelect.options[1]?.textContent).toBe('Cases (1 items)'));

  clickButton(target, 'Add test case');
  setFieldValue(findControl(target, 'Input prompt / message', HTMLTextAreaElement), 'Bye');
  setFieldValue(findControl(target, 'Expected output', HTMLTextAreaElement), 'Goodbye');
  clickButton(target, 'Save test case');

  await eventually(() => expect(datasetSelect.options[1]?.textContent).toBe('Cases (2 items)'));

  const deleteButtons = target.querySelectorAll<HTMLButtonElement>('[data-item-delete]');
  expect(deleteButtons.length).toBe(2);
  deleteButtons[1].click();

  await eventually(() => expect(datasetSelect.options[1]?.textContent).toBe('Cases (1 items)'));
});

it('omits stale grader fields when switching from substring or regex to json_schema or llm_rubric', async () => {
  const requests: Array<{ graders: Record<string, unknown>[] }> = [];
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'POST /api/v1/evals/runs': async (request) => {
        requests.push((await request.json()) as { graders: Record<string, unknown>[] });
        return { id: 'run-clean', revision_id: 'revision', status: 'queued', estimated_cost_usd: 0 };
      },
      'GET /api/v1/evals/runs/run-clean': {
        id: 'run-clean',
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
    { publication: basePublication, revisions: baseRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));

  // Grader 1 starts as substring with case_sensitive & trim_whitespace; fill substring then switch to json_schema
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Grader 1 substring"]')!, 'hello');
  setFieldValue(target.querySelector<HTMLSelectElement>('[aria-label="Grader 1 type"]')!, 'json_schema');
  setFieldValue(target.querySelector<HTMLTextAreaElement>('[aria-label="Grader 1 JSON schema"]')!, '{"type":"object"}');

  // Grader 2: set regex pattern then switch to llm_rubric
  clickButton(target, 'Add grader');
  setFieldValue(target.querySelector<HTMLSelectElement>('[aria-label="Grader 2 type"]')!, 'regex');
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Grader 2 pattern"]')!, '^ok$');
  setFieldValue(target.querySelector<HTMLSelectElement>('[aria-label="Grader 2 type"]')!, 'llm_rubric');
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Grader 2 rubric"]')!, 'Be concise');

  clickButton(target, 'Run evaluation');
  await eventually(() => expect(requests).toHaveLength(1));

  expect(requests[0].graders).toEqual([
    { name: 'expected_match', type: 'json_schema', schema: { type: 'object' } },
    { name: 'grader_2', type: 'llm_rubric', rubric: 'Be concise' }
  ]);
});

it('preserves and inspects the first created run when the second comparison run fails', async () => {
  let postCount = 0;
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'POST /api/v1/evals/runs': async () => {
        postCount += 1;
        if (postCount === 1) {
          return {
            id: 'run11111-1111-4111-8111-111111111111',
            revision_id: 'rev11111-1111-4111-8111-111111111111',
            route_slug: 'support',
            status: 'queued',
            total_items: 0,
            passed_items: 0,
            estimated_cost_usd: 0
          };
        }
        return problem(500, 'Budget exceeded for second run');
      },
      'GET /api/v1/evals/runs/run11111-1111-4111-8111-111111111111': {
        id: 'run11111-1111-4111-8111-111111111111',
        revision_id: 'rev11111-1111-4111-8111-111111111111',
        route_slug: 'support',
        status: 'queued',
        total_items: 0,
        passed_items: 0,
        estimated_cost_usd: 0,
        results: []
      }
    }),
    ['read', 'configure']
  );

  const twoRevisions = [
    { ...baseRevisions[0], id: 'rev11111-1111-4111-8111-111111111111' },
    { ...baseRevisions[0], id: 'rev22222-2222-4222-8222-222222222222', current: false }
  ];

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));
  setFieldValue(findControl(target, 'Compare revision (optional)', HTMLSelectElement), twoRevisions[1].id);
  clickButton(target, 'Run side-by-side comparison');

  await eventually(() => {
    expect(target.textContent).toContain('run11111');
    expect(target.textContent).toContain('rev22222');
    expect(target.querySelector('[data-testid="eval-run-detail"]')?.textContent).toContain('Run run11111');
  });
});

it('aborts superseded inspectRun requests and prevents stale responses from overwriting newer selections', async () => {
  const firstRunDeferred = deferred<Response>();
  const secondRunDeferred = deferred<Response>();
  let firstSignal: AbortSignal | undefined;

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'GET /api/v1/evals/runs': {
        items: [
          {
            id: 'runA1111-1111-4111-8111-111111111111',
            revision_id: 'revision',
            route_slug: 'support',
            status: 'completed',
            total_items: 1,
            passed_items: 1,
            estimated_cost_usd: 0.01
          },
          {
            id: 'runB2222-2222-4222-8222-222222222222',
            revision_id: 'revision',
            route_slug: 'support',
            status: 'completed',
            total_items: 1,
            passed_items: 0,
            estimated_cost_usd: 0.02
          }
        ]
      },
      'GET /api/v1/evals/runs/runA1111-1111-4111-8111-111111111111': (request) => {
        firstSignal = request.signal;
        return firstRunDeferred.promise;
      },
      'GET /api/v1/evals/runs/runB2222-2222-4222-8222-222222222222': () => secondRunDeferred.promise
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: baseRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr').length).toBe(2));

  const rows = target.querySelectorAll('tbody tr');
  const inspectA = findButton(rows[0], 'Inspect')!;
  const inspectB = findButton(rows[1], 'Inspect')!;

  inspectA.click();
  await eventually(() => expect(inspectA.getAttribute('aria-busy')).toBe('true'));
  expect(target.textContent).toContain('Loading evaluation run details…');

  inspectB.click();
  await eventually(() => expect(firstSignal?.aborted).toBe(true));

  secondRunDeferred.resolve(
    new Response(
      JSON.stringify({
        id: 'runB2222-2222-4222-8222-222222222222',
        revision_id: 'revision',
        route_slug: 'support',
        status: 'completed',
        total_items: 1,
        passed_items: 0,
        estimated_cost_usd: 0.02,
        results: []
      }),
      { status: 200, headers: { 'Content-Type': 'application/json' } }
    )
  );
  firstRunDeferred.resolve(
    new Response(
      JSON.stringify({
        id: 'runA1111-1111-4111-8111-111111111111',
        revision_id: 'revision',
        route_slug: 'support',
        status: 'completed',
        total_items: 1,
        passed_items: 1,
        estimated_cost_usd: 0.01,
        results: []
      }),
      { status: 200, headers: { 'Content-Type': 'application/json' } }
    )
  );

  await eventually(() =>
    expect(target.querySelector('[data-testid="eval-run-detail"]')?.textContent).toContain('Run runB2222')
  );
  expect(target.querySelector('[data-testid="eval-run-detail"]')?.textContent).not.toContain('Run runA1111');
});
