import { expect, it, onTestFinished, vi } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { EVAL_RUN_POLL_INTERVAL_MS } from './evalApi.js';
import PromptEvalPanel from './PromptEvalPanel.svelte';
import type { RevisionSummary } from './publicationApi.js';
import { formatRevisionLabel } from './revisionFormat.js';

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

const twoRevisions = [
  {
    id: 'revision-a',
    publication_id: 'prompt',
    digest: 'a'.repeat(64),
    created_at: '2026-12-26T10:00:00Z',
    created_by: 'author',
    current: true,
    labels: []
  },
  {
    id: 'revision-b',
    publication_id: 'prompt',
    digest: 'b'.repeat(64),
    created_at: '2026-12-25T10:00:00Z',
    created_by: 'author',
    current: false,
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
    {
      publication: basePublication,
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
  await eventually(() =>
    expect(target.querySelector('[data-testid="eval-run-progress"]')?.textContent).toContain('Evaluation is queued')
  );
  expect(requests).toEqual([
    expect.objectContaining({
      prompt_id: 'prompt',
      revision_id: 'revision',
      route_slug: 'support',
      dataset_id: 'cases',
      max_cost_usd: 0.25,
      graders: [{ name: 'expected_match', type: 'json_schema', schema: { type: 'object' } }]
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
      'GET /api/v1/evals/runs/*/diff': {
        baseline: runA,
        candidate: runB,
        summary: {
          total_items: 0,
          shared_items: 0,
          regressed: 0,
          improved: 0,
          unchanged: 0,
          changed: 0,
          baseline_only: 0,
          candidate_only: 0,
          unmatched: 0,
          cost_delta_usd: 0.0033
        },
        items: []
      },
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

it('renders QueryError with a working Retry button when the routes query fails', async () => {
  let routeAttempts = 0;
  serve(
    routes({
      'GET /api/v1/routes': () => {
        routeAttempts += 1;
        if (routeAttempts === 1) return problem(503, 'Route directory unavailable');
        return { items: [{ slug: 'support', state: 'active', project_id: 'project' }] };
      },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => {
    expect(target.textContent).toContain('Could not load routes');
    expect(target.textContent).toContain('Route directory unavailable');
    expect(findButton(target, 'Retry')).toBeTruthy();
  });
  expect(findButton(target, 'Run evaluation')?.disabled).toBe(true);

  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));
  expect(target.textContent).not.toContain('Could not load routes');
});

it('updates datasetOptions item counts immediately when adding and deleting dataset items', async () => {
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
      'DELETE /api/v1/evals/datasets/cases/items/item-1': () => undefined,
      'DELETE /api/v1/evals/datasets/cases/items/item-2': () => undefined,
      'POST /api/v1/evals/datasets': { id: 'new', name: 'New cases', item_count: 0 }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  const datasetSelect = target.querySelector<HTMLSelectElement>('[aria-label="Evaluation dataset"]')!;
  await eventually(() => expect(datasetSelect.options[1]?.textContent).toBe('Cases (1 items)'));

  const add = findButton(target, 'Add test case')!;
  expect(add.getAttribute('aria-expanded')).toBe('false');
  clickButton(target, 'Add test case');
  expect(add.getAttribute('aria-expanded')).toBe('true');
  expect(document.getElementById(add.getAttribute('aria-controls')!)?.textContent).toContain('Save test case');
  findButton(target, 'Save test case')!.focus();
  setFieldValue(findControl(target, 'Input prompt / message', HTMLTextAreaElement), 'Bye');
  setFieldValue(findControl(target, 'Expected output', HTMLTextAreaElement), 'Goodbye');
  clickButton(target, 'Save test case');

  await eventually(() => expect(datasetSelect.options[1]?.textContent).toBe('Cases (2 items)'));

  await eventually(() => expect(document.activeElement).toBe(add));
  expect(add.hasAttribute('aria-controls')).toBe(false);
  const deleteButtons = target.querySelectorAll<HTMLButtonElement>('[data-item-delete]');
  expect(deleteButtons).toHaveLength(2);
  deleteButtons[1].focus();
  deleteButtons[1].click();
  await eventually(() => expect(findButton(target, 'Delete test case')).toBeTruthy());
  clickButton(target, 'Delete test case');
  await eventually(() => expect(datasetSelect.options[1]?.textContent).toBe('Cases (1 items)'));
  await eventually(() => expect(document.activeElement).toBe(deleteButtons[0]));
  deleteButtons[0].click();
  await eventually(() => expect(findButton(target, 'Delete test case')).toBeTruthy());
  clickButton(target, 'Delete test case');
  await eventually(() => expect(document.activeElement).toBe(add));

  const create = findButton(target, 'New dataset')!;
  clickButton(target, 'New dataset');
  expect(create.getAttribute('aria-expanded')).toBe('true');
  expect(document.getElementById(create.getAttribute('aria-controls')!)?.textContent).toContain('Create dataset');
  setFieldValue(findControl(target, 'Dataset name', HTMLInputElement), 'New cases');
  findButton(target, 'Create dataset')!.focus();
  clickButton(target, 'Create dataset');
  await eventually(() => expect(document.activeElement).toBe(create));
  expect(create.hasAttribute('aria-controls')).toBe(false);
  clickButton(target, 'Add grader');
  const remove = target.querySelector<HTMLButtonElement>('[data-grader-remove]')!;
  remove.focus();
  remove.click();
  await eventually(() => expect(document.activeElement).toBe(findButton(target, 'Add grader')));
});

it('omits stale grader fields when switching from substring or regex to json_schema or llm_rubric', async () => {
  const requests: Array<{ graders: Array<Record<string, unknown>> }> = [];
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'POST /api/v1/evals/runs': async (request) => {
        requests.push((await request.json()) as { graders: Array<Record<string, unknown>> });
        return { id: 'run-1', revision_id: 'revision-a', status: 'queued', estimated_cost_usd: 0 };
      },
      'GET /api/v1/evals/runs/run-1': {
        id: 'run-1',
        revision_id: 'revision-a',
        status: 'queued',
        estimated_cost_usd: 0,
        results: []
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));

  // Populate substring value, then switch to regex and populate pattern, then switch to llm_rubric.
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Grader 1 substring"]')!, 'hello');
  setFieldValue(target.querySelector<HTMLSelectElement>('[aria-label="Grader 1 type"]')!, 'regex');
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Grader 1 pattern"]')!, '^hello');
  setFieldValue(target.querySelector<HTMLSelectElement>('[aria-label="Grader 1 type"]')!, 'llm_rubric');
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Grader 1 rubric"]')!, 'Polite and concise');

  clickButton(target, 'Run evaluation');
  await eventually(() => expect(requests).toHaveLength(1));

  expect(requests[0].graders).toEqual([{ name: 'expected_match', type: 'llm_rubric', rubric: 'Polite and concise' }]);
  expect(requests[0].graders[0]).not.toHaveProperty('value');
  expect(requests[0].graders[0]).not.toHaveProperty('pattern');
  expect(requests[0].graders[0]).not.toHaveProperty('case_sensitive');
  expect(requests[0].graders[0]).not.toHaveProperty('trim_whitespace');
});

it('preserves and inspects the first created run when the second comparison run fails', async () => {
  let createCalls = 0;
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'POST /api/v1/evals/runs': () => {
        createCalls += 1;
        if (createCalls === 1) {
          return {
            id: 'run-first123',
            revision_id: 'revision-a',
            route_slug: 'support',
            status: 'queued',
            total_items: 1,
            passed_items: 0,
            estimated_cost_usd: 0
          };
        }
        return problem(429, 'Quota exceeded');
      },
      'GET /api/v1/evals/runs/run-first123': {
        id: 'run-first123',
        revision_id: 'revision-a',
        route_slug: 'support',
        status: 'queued',
        total_items: 1,
        passed_items: 0,
        estimated_cost_usd: 0,
        results: []
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));

  setFieldValue(findControl(target, 'Compare revision (optional)', HTMLSelectElement), 'revision-b');
  clickButton(target, 'Run side-by-side comparison');

  await eventually(() => {
    const alert = target.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('run-firs');
    expect(alert?.textContent).toContain('revision');
    expect(alert?.textContent).toContain('Quota exceeded');
    expect(target.querySelector('[data-testid="eval-run-detail"]')?.textContent).toContain('Run run-firs');
  });
});

it('shows loading state and aborts superseded getEvalRun requests when inspecting another run', async () => {
  const firstRunGate = deferred<object>();
  const secondRunGate = deferred<object>();
  let firstSignal!: AbortSignal;

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'GET /api/v1/evals/runs': {
        items: [
          {
            id: 'run-11111111',
            revision_id: 'revision-a',
            route_slug: 'support',
            status: 'completed',
            total_items: 1,
            passed_items: 1,
            estimated_cost_usd: 0.01
          },
          {
            id: 'run-22222222',
            revision_id: 'revision-b',
            route_slug: 'support',
            status: 'completed',
            total_items: 1,
            passed_items: 0,
            estimated_cost_usd: 0.02
          }
        ]
      },
      'GET /api/v1/evals/runs/run-11111111': (request) => {
        firstSignal = request.signal;
        return firstRunGate.promise;
      },
      'GET /api/v1/evals/runs/run-22222222': () => secondRunGate.promise
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));

  const rows = target.querySelectorAll('tbody tr');
  const inspectFirst = findButton(rows[0], 'Inspect')!;
  const inspectSecond = findButton(rows[1], 'Inspect')!;

  inspectFirst.click();
  await eventually(() => expect(inspectFirst.getAttribute('aria-busy')).toBe('true'));

  inspectSecond.click();
  await eventually(() => {
    expect(firstSignal.aborted).toBe(true);
    expect(inspectFirst.getAttribute('aria-pressed')).toBe('false');
    expect(inspectSecond.getAttribute('aria-pressed')).toBe('true');
    expect(inspectSecond.getAttribute('aria-busy')).toBe('true');
  });

  secondRunGate.resolve({
    id: 'run-22222222',
    revision_id: 'revision-b',
    route_slug: 'support',
    status: 'completed',
    total_items: 1,
    passed_items: 0,
    estimated_cost_usd: 0.02,
    results: []
  });

  await eventually(() =>
    expect(target.querySelector('[data-testid="eval-run-detail"]')?.textContent).toContain('Run run-2222')
  );

  // Resolving the superseded first run does not overwrite the second run's detail.
  firstRunGate.resolve({
    id: 'run-11111111',
    revision_id: 'revision-a',
    route_slug: 'support',
    status: 'completed',
    total_items: 1,
    passed_items: 1,
    estimated_cost_usd: 0.01,
    results: []
  });
  await Promise.resolve();
  expect(target.querySelector('[data-testid="eval-run-detail"]')?.textContent).toContain('Run run-2222');
});

it('formats target and compare revision dropdowns using the shared revision label helper', async () => {
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [] }
    }),
    ['read', 'configure']
  );

  const evalRevisions: RevisionSummary[] = [
    {
      id: 'aaaa1111-1111-4111-8111-111111111111',
      publication_id: 'prompt',
      digest: 'a'.repeat(64),
      created_at: '2026-12-27T08:00:00Z',
      created_by: 'author',
      current: true,
      labels: ['production']
    },
    {
      id: 'bbbb2222-2222-4222-8222-222222222222',
      publication_id: 'prompt',
      digest: 'b'.repeat(64),
      created_at: '2026-12-26T08:00:00Z',
      created_by: 'author',
      current: false,
      labels: ['staging']
    }
  ];

  const { target } = mountWithState(
    PromptEvalPanel,
    {
      publication: {
        id: 'prompt',
        revision_id: evalRevisions[0].id,
        project_id: 'project',
        kind: 'prompt',
        name: 'Support',
        retired: false,
        etag: 'etag',
        draft: { name: 'Support', project_id: 'project' }
      },
      revisions: evalRevisions,
      canManage: true
    },
    { attach: true }
  );

  const expectedLabels = evalRevisions.map((rev) => formatRevisionLabel(rev));
  const targetRevision = findControl(target, 'Target revision', HTMLSelectElement);
  const compareRevision = findControl(target, 'Compare revision (optional)', HTMLSelectElement);

  expect(
    Array.from(targetRevision.options)
      .slice(1)
      .map((o) => o.textContent)
  ).toEqual(expectedLabels);
  expect(
    Array.from(compareRevision.options)
      .slice(1)
      .map((o) => o.textContent)
  ).toEqual(expectedLabels);
});

it('bulk imports JSONL items and refreshes the dataset item count, and exports JSONL', async () => {
  const importedPayloads: Array<{ format?: string; content: string }> = [];
  let exportedCount = 0;

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 1 }] },
      'GET /api/v1/evals/datasets/cases/items': {
        items: [{ id: 'item-1', input: 'Existing', variables: {}, expected_output: 'Yes', metadata: {} }]
      },
      'POST /api/v1/evals/datasets/cases/items/import': async (request: Request) => {
        const body = (await request.json()) as { format?: string; content: string };
        importedPayloads.push(body);
        return new Response(
          JSON.stringify({
            created_count: 2,
            item_count: 3,
            items: [
              { id: 'item-2', dataset_id: 'cases', input: 'Q1', variables: {}, expected_output: 'A1', metadata: {} },
              { id: 'item-3', dataset_id: 'cases', input: 'Q2', variables: {}, expected_output: 'A2', metadata: {} }
            ]
          }),
          { status: 201, headers: { 'Content-Type': 'application/json' } }
        );
      },
      'GET /api/v1/evals/datasets/cases/export.jsonl': () => {
        exportedCount++;
        return new Response('{"input":"Existing","variables":{},"expected_output":"Yes","metadata":{}}\n', {
          status: 200,
          headers: { 'Content-Type': 'application/x-ndjson' }
        });
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    {
      publication: {
        id: 'prompt',
        revision_id: 'rev-1',
        project_id: 'project',
        kind: 'prompt',
        name: 'Support',
        retired: false,
        etag: 'etag',
        draft: { name: 'Support', project_id: 'project' }
      },
      revisions: [
        {
          id: 'rev-1',
          publication_id: 'prompt',
          digest: 'a'.repeat(64),
          created_at: '2026-12-27T08:00:00Z',
          created_by: 'author',
          current: true,
          labels: ['production']
        }
      ],
      canManage: true
    },
    { attach: true }
  );

  const datasetSelect = () => target.querySelector<HTMLSelectElement>('select[aria-label="Evaluation dataset"]')!;
  await eventually(() => expect(datasetSelect().value).toBe('cases'));

  clickButton(target, 'Import items');
  await eventually(() => expect(target.querySelector('[data-testid="bulk-import-dataset-dialog"]')).not.toBeNull());

  const dialog = target.querySelector<HTMLElement>('[data-testid="bulk-import-dataset-dialog"]')!;
  const contentArea = findControl(dialog, 'Payload content', HTMLTextAreaElement);
  contentArea.value = '{"input":"Q1","expected_output":"A1"}\n{"input":"Q2","expected_output":"A2"}';
  contentArea.dispatchEvent(new Event('input', { bubbles: true }));

  await eventually(() => {
    const submitBtn = Array.from(dialog.querySelectorAll<HTMLButtonElement>('button')).find(
      (btn) => btn.textContent?.trim() === 'Import items'
    );
    expect(submitBtn?.disabled).toBe(false);
  });
  clickButton(dialog, 'Import items');

  await eventually(() => {
    expect(importedPayloads).toHaveLength(1);
    expect(target.querySelector('[data-testid="bulk-import-dataset-dialog"]')).toBeNull();
  });
  expect(importedPayloads[0]).toEqual({
    format: 'jsonl',
    content: '{"input":"Q1","expected_output":"A1"}\n{"input":"Q2","expected_output":"A2"}'
  });
  expect(datasetSelect().selectedOptions[0]?.textContent).toContain('3 items');

  const origCreate = URL.createObjectURL;
  const origRevoke = URL.revokeObjectURL;
  URL.createObjectURL = () => 'blob:mock';
  URL.revokeObjectURL = () => {};
  try {
    clickButton(target, 'Export JSONL');
    await eventually(() => expect(exportedCount).toBe(1));
  } finally {
    URL.createObjectURL = origCreate;
    URL.revokeObjectURL = origRevoke;
  }
});

it('aborts a dataset download when the selection changes and clears scoped export errors', async () => {
  const first = deferred<Response>();
  const seen: Request[] = [];
  serve(
    routes({
      'GET /api/v1/routes': { items: [] },
      'GET /api/v1/evals/datasets': {
        items: [
          { id: 'first', name: 'First', item_count: 1 },
          { id: 'second', name: 'Second', item_count: 2 }
        ]
      },
      'GET /api/v1/evals/datasets/first/items': { items: [] },
      'GET /api/v1/evals/datasets/second/items': { items: [] },
      'GET /api/v1/evals/datasets/first/export.jsonl': (req: Request) => {
        seen.push(req);
        return first.promise;
      },
      'GET /api/v1/evals/datasets/second/export.jsonl': () => problem(500, 'Could not export Second.')
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );
  const dataset = () => target.querySelector<HTMLSelectElement>('select[aria-label="Evaluation dataset"]')!;
  await eventually(() => expect(dataset().value).toBe('first'));
  clickButton(target, 'Export JSONL');
  await eventually(() => expect(seen).toHaveLength(1));
  setFieldValue(dataset(), 'second');
  await eventually(() => expect(seen[0].signal.aborted).toBe(true));
  first.resolve(new Response('{}'));
  clickButton(target, 'Export JSONL');
  await eventually(() => expect(target.textContent).toContain('Could not export Second.'));
  setFieldValue(dataset(), 'first');
  await eventually(() => expect(target.textContent).not.toContain('Could not export Second.'));
});

it('paginates and filters test cases, omits limit=200 on list items, and requires confirmation to delete', async () => {
  const seenItemUrls: string[] = [];
  const deletedIds: string[] = [];
  const items = Array.from({ length: 30 }, (_, idx) => ({
    id: `item-${idx + 1}`,
    input: idx === 27 ? 'Billing refund request' : `Prompt case ${idx + 1}`,
    variables: {},
    expected_output: idx === 27 ? 'Issue refund' : `Answer ${idx + 1}`
  }));

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': {
        items: [
          { id: 'cases', name: 'Cases', item_count: 30 },
          { id: 'other', name: 'Other', item_count: 1 }
        ]
      },
      'GET /api/v1/evals/datasets/cases/items': (request: Request) => {
        seenItemUrls.push(request.url);
        return { items };
      },
      'GET /api/v1/evals/datasets/other/items': {
        items: [{ id: 'other-1', input: 'Other case', variables: {}, expected_output: 'Other answer' }]
      },
      'DELETE /api/v1/evals/datasets/cases/items/*': (_request: Request, [id]) => {
        deletedIds.push(id);
        return undefined;
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('.item-row')).toHaveLength(25));
  expect(seenItemUrls).toHaveLength(1);
  expect(new URL(seenItemUrls[0]).searchParams.has('limit')).toBe(false);

  // Page 1 shows 1-25 of 30, Previous is disabled, Next is enabled.
  expect(target.textContent).toContain('Showing 1–25 of 30');
  expect(findButton(target, 'Previous')?.disabled).toBe(true);
  expect(findButton(target, 'Next')?.disabled).toBe(false);

  // Navigate to Page 2 (items 26-30).
  clickButton(target, 'Next');
  await eventually(() => expect(target.querySelectorAll('.item-row')).toHaveLength(5));
  expect(target.textContent).toContain('Showing 26–30 of 30');
  expect(findButton(target, 'Previous')?.disabled).toBe(false);
  expect(findButton(target, 'Next')?.disabled).toBe(true);

  // Filter matches item 28 by expected output and resets to page 1.
  const filterInput = target.querySelector<HTMLInputElement>('input[aria-label="Filter test cases"]')!;
  setFieldValue(filterInput, 'issue refund');
  await eventually(() => expect(target.querySelectorAll('.item-row')).toHaveLength(1));
  expect(target.textContent).toContain('Billing refund request');
  expect(target.textContent).toContain('Showing 1–1 of 1');

  // Clicking Delete opens ConfirmDialog with danger button and input preview; canceling keeps item intact.
  const deleteBtn = target.querySelector<HTMLButtonElement>('[data-item-delete]')!;
  deleteBtn.focus();
  deleteBtn.click();
  await eventually(() => {
    const confirmBtn = findButton(target, 'Delete test case');
    expect(confirmBtn).toBeTruthy();
    expect(confirmBtn?.className).toContain('danger');
    expect(target.textContent).toContain('Billing refund request');
  });

  const confirmDialog = target.querySelector<HTMLDialogElement>('dialog[open]')!;
  clickButton(confirmDialog, 'Cancel');
  await eventually(() => expect(target.querySelector('dialog[open]')).toBeNull());
  expect(deletedIds).toHaveLength(0);
  expect(target.querySelectorAll('.item-row')).toHaveLength(1);

  // Confirming deletes the item and restores focus.
  deleteBtn.focus();
  deleteBtn.click();
  await eventually(() => expect(findButton(target, 'Delete test case')).toBeTruthy());
  clickButton(target, 'Delete test case');
  await eventually(() => expect(deletedIds).toEqual(['item-28']));
  expect(target.textContent).toContain('No test cases match "issue refund".');

  // Switching datasets clears the filter query and shows the other dataset's items.
  const datasetSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Evaluation dataset"]')!;
  setFieldValue(datasetSelect, 'other');
  await eventually(() => expect(target.textContent).toContain('Other case'));
  expect(target.querySelector<HTMLInputElement>('input[aria-label="Filter test cases"]')?.value).toBe('');
});

it('clamps to the previous page when deleting the last item on the final page', async () => {
  const items = Array.from({ length: 26 }, (_, idx) => ({
    id: `item-${idx + 1}`,
    input: `Case ${idx + 1}`,
    variables: {},
    expected_output: `Out ${idx + 1}`
  }));

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 26 }] },
      'GET /api/v1/evals/datasets/cases/items': { items },
      'DELETE /api/v1/evals/datasets/cases/items/item-26': () => undefined
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('.item-row')).toHaveLength(25));
  clickButton(target, 'Next');
  await eventually(() => expect(target.querySelectorAll('.item-row')).toHaveLength(1));
  expect(target.textContent).toContain('Showing 26–26 of 26');

  const lastDelete = target.querySelector<HTMLButtonElement>('[data-item-delete]')!;
  lastDelete.focus();
  lastDelete.click();
  await eventually(() => expect(findButton(target, 'Delete test case')).toBeTruthy());
  clickButton(target, 'Delete test case');

  await eventually(() => {
    expect(target.querySelectorAll('.item-row')).toHaveLength(25);
    expect(target.textContent).toContain('Showing 1–25 of 25');
  });
});

it('renders per-item run diffs with summary deltas, grader score changes, and working filter tabs', async () => {
  const runA = {
    id: '11111111-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
    project_id: 'project',
    dataset_id: 'ds-support',
    prompt_id: 'prompt',
    revision_id: 'revision-a',
    route_slug: 'support',
    graders: [],
    max_items: 50,
    status: 'completed',
    total_items: 3,
    completed_items: 3,
    passed_items: 2,
    failed_items: 1,
    error_items: 0,
    estimated_cost_usd: 0.015,
    mean_latency_ms: 200,
    created_at: '2026-12-27T10:15:00Z'
  };
  const runB = {
    ...runA,
    id: '22222222-bbbb-4bbb-8bbb-bbbbbbbbbbbb',
    revision_id: 'revision-b',
    passed_items: 2,
    failed_items: 1,
    estimated_cost_usd: 0.012,
    mean_latency_ms: 170,
    created_at: '2026-12-28T10:15:00Z'
  };

  let diffQueryUrl = '';
  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'ds-support', name: 'Support Golden Set', item_count: 4 }] },
      'GET /api/v1/evals/runs': { items: [runA, runB] },
      'GET /api/v1/evals/runs/*/diff': (request: Request) => {
        diffQueryUrl = request.url;
        return {
          baseline: runA,
          candidate: runB,
          summary: {
            total_items: 4,
            shared_items: 3,
            regressed: 1,
            improved: 1,
            unchanged: 1,
            changed: 3,
            baseline_only: 1,
            candidate_only: 0,
            unmatched: 1,
            baseline_pass_rate: 2 / 3,
            candidate_pass_rate: 2 / 3,
            pass_rate_delta: 0,
            cost_delta_usd: -0.003,
            mean_latency_delta_ms: -30
          },
          items: [
            {
              item_id: 'aaaa1111-1111-4111-8111-111111111111',
              classification: 'regressed',
              status_changed: true,
              output_changed: true,
              input: 'Refund my order',
              baseline_expected_output: 'Refund issued',
              candidate_expected_output: 'Refund issued',
              baseline_status: 'passed',
              candidate_status: 'failed',
              baseline_output: 'Refund issued',
              candidate_output: 'Contact support later',
              latency_delta_ms: 45,
              cost_delta_usd: -0.001,
              graders: [
                {
                  name: 'exact_match',
                  type: 'exact_match',
                  baseline_passed: true,
                  candidate_passed: false,
                  baseline_score: 1,
                  candidate_score: 0,
                  score_delta: -1
                }
              ]
            },
            {
              item_id: 'bbbb2222-2222-4222-8222-222222222222',
              classification: 'improved',
              status_changed: true,
              output_changed: true,
              input: 'Reset password',
              baseline_expected_output: 'Password link sent',
              candidate_expected_output: 'Password link sent',
              baseline_status: 'failed',
              candidate_status: 'passed',
              baseline_output: 'Try again',
              candidate_output: 'Password link sent',
              latency_delta_ms: -20,
              cost_delta_usd: -0.001,
              graders: [
                {
                  name: 'exact_match',
                  type: 'exact_match',
                  baseline_passed: false,
                  candidate_passed: true,
                  baseline_score: 0,
                  candidate_score: 1,
                  score_delta: 1
                }
              ]
            },
            {
              item_id: 'cccc3333-3333-4333-8333-333333333333',
              classification: 'unchanged',
              status_changed: false,
              output_changed: false,
              input: 'Hours of operation',
              baseline_expected_output: '9am-5pm',
              candidate_expected_output: '9am-5pm',
              baseline_status: 'passed',
              candidate_status: 'passed',
              baseline_output: '9am-5pm',
              candidate_output: '9am-5pm',
              graders: [
                {
                  name: 'exact_match',
                  type: 'exact_match',
                  baseline_passed: true,
                  candidate_passed: true,
                  baseline_score: 1,
                  candidate_score: 1,
                  score_delta: 0
                }
              ]
            },
            {
              item_id: 'dddd4444-4444-4444-8444-444444444444',
              classification: 'baseline_only',
              status_changed: true,
              output_changed: true,
              input: 'Legacy FAQ',
              baseline_expected_output: 'Legacy answer',
              baseline_status: 'passed',
              baseline_output: 'Legacy answer',
              graders: []
            }
          ]
        };
      },
      'GET /api/v1/evals/runs/*': (_req, [id]) => (id === runA.id ? { ...runA, results: [] } : { ...runB, results: [] })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));
  const rows = target.querySelectorAll('tbody tr');
  findButton(rows[0], 'Inspect')?.click();
  findButton(rows[1], 'Compare')?.click();

  await eventually(() => expect(target.querySelectorAll('[data-testid="eval-diff-item"]')).toHaveLength(4));
  expect(new URL(diffQueryUrl).searchParams.get('compare_to')).toBe(runB.id);

  const deltas = target.querySelector('[data-testid="eval-diff-deltas"]');
  expect(deltas?.textContent).toContain('Regressions: 1');
  expect(deltas?.textContent).toContain('Improvements: 1');
  expect(deltas?.textContent).toContain('Unchanged: 1');
  expect(deltas?.textContent).toContain('Unmatched: 1');
  expect(deltas?.textContent).toContain('Cost -$0.0030');
  expect(deltas?.textContent).toContain('Latency -30 ms');

  const comparison = target.querySelector('[data-testid="eval-run-comparison"]')!;
  expect(comparison.textContent).toContain('Refund my order');
  expect(comparison.textContent).toContain('Contact support later');
  expect(comparison.textContent).toContain('exact_match: pass (1.00) → fail (0.00) [-1.00]');

  // Filter to Regressions
  const regressionsRadio = comparison.querySelector<HTMLInputElement>('input[type="radio"][value="regressed"]')!;
  regressionsRadio.click();
  await eventually(() => expect(comparison.querySelectorAll('[data-testid="eval-diff-item"]')).toHaveLength(1));
  expect(comparison.querySelector('[data-testid="eval-diff-item"]')?.getAttribute('data-classification')).toBe(
    'regressed'
  );

  // Filter to Improvements
  const improvementsRadio = comparison.querySelector<HTMLInputElement>('input[type="radio"][value="improved"]')!;
  improvementsRadio.click();
  await eventually(() => expect(comparison.querySelectorAll('[data-testid="eval-diff-item"]')).toHaveLength(1));
  expect(comparison.querySelector('[data-testid="eval-diff-item"]')?.getAttribute('data-classification')).toBe(
    'improved'
  );
  expect(comparison.textContent).toContain('Password link sent');

  // Filter to Changed (regressed + improved + baseline_only = 3)
  const changedRadio = comparison.querySelector<HTMLInputElement>('input[type="radio"][value="changed"]')!;
  changedRadio.click();
  await eventually(() => expect(comparison.querySelectorAll('[data-testid="eval-diff-item"]')).toHaveLength(3));
});

it('exports eval run results as CSV and JSONL and surfaces export errors cleanly', async () => {
  const runA = {
    id: '11111111-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
    project_id: 'project',
    dataset_id: 'ds-support',
    prompt_id: 'prompt',
    revision_id: 'revision-a',
    route_slug: 'support',
    graders: [],
    max_items: 50,
    status: 'completed',
    total_items: 1,
    completed_items: 1,
    passed_items: 1,
    failed_items: 0,
    error_items: 0,
    estimated_cost_usd: 0.005,
    created_at: '2026-12-27T10:15:00Z'
  };
  let csvExports = 0;
  let jsonlExports = 0;
  let failJsonl = false;

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'ds-support', name: 'Support Golden Set', item_count: 1 }] },
      'GET /api/v1/evals/runs': { items: [runA] },
      'GET /api/v1/evals/runs/*/export.csv': () => {
        csvExports += 1;
        return new Response('id,status\r\nres-1,passed\r\n', {
          status: 200,
          headers: { 'Content-Type': 'text/csv; charset=utf-8' }
        });
      },
      'GET /api/v1/evals/runs/*/export.jsonl': () => {
        jsonlExports += 1;
        if (failJsonl) return problem(500, 'Run export failed.');
        return new Response('{"id":"res-1","status":"passed"}\n', {
          status: 200,
          headers: { 'Content-Type': 'application/x-ndjson; charset=utf-8' }
        });
      },
      'GET /api/v1/evals/runs/*': { ...runA, results: [] }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(1));
  findButton(target.querySelector('tbody tr')!, 'Inspect')?.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-run-detail"]')).not.toBeNull());

  const detail = target.querySelector<HTMLElement>('[data-testid="eval-run-detail"]')!;
  const origCreate = URL.createObjectURL;
  const origRevoke = URL.revokeObjectURL;
  URL.createObjectURL = () => 'blob:mock';
  URL.revokeObjectURL = () => {};
  try {
    clickButton(detail, 'Export CSV');
    await eventually(() => expect(csvExports).toBe(1));

    clickButton(detail, 'Export JSONL');
    await eventually(() => expect(jsonlExports).toBe(1));

    failJsonl = true;
    clickButton(detail, 'Export JSONL');
    await eventually(() => expect(detail.textContent).toContain('Run export failed.'));

    clickButton(detail, 'Dismiss');
    await eventually(() => expect(detail.textContent).not.toContain('Run export failed.'));
  } finally {
    URL.createObjectURL = origCreate;
    URL.revokeObjectURL = origRevoke;
  }
});

it('toggles Inspect and Compare off, disables Compare on the inspected run, supports guided single-run comparison, and restores focus on dismiss', async () => {
  const runA = {
    id: '11111111-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
    dataset_id: 'ds-support',
    revision_id: 'revision-a',
    route_slug: 'support',
    status: 'completed',
    total_items: 10,
    completed_items: 10,
    passed_items: 9,
    estimated_cost_usd: 0.0123,
    mean_latency_ms: 420,
    created_at: '2026-12-27T10:15:00Z'
  };
  const runB = {
    id: '22222222-bbbb-4bbb-8bbb-bbbbbbbbbbbb',
    dataset_id: 'ds-support',
    revision_id: 'revision-b',
    route_slug: 'support',
    status: 'completed',
    total_items: 10,
    completed_items: 10,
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
      'GET /api/v1/evals/runs/*/diff': {
        baseline: runA,
        candidate: runB,
        summary: {
          total_items: 0,
          shared_items: 0,
          regressed: 0,
          improved: 0,
          unchanged: 0,
          changed: 0,
          baseline_only: 0,
          candidate_only: 0,
          unmatched: 0,
          cost_delta_usd: 0.0033
        },
        items: []
      },
      'GET /api/v1/evals/runs/*': (_req, [id]) => (id === runA.id ? { ...runA, results: [] } : { ...runB, results: [] })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));
  const rows = target.querySelectorAll('tbody tr');
  const inspectA = findButton(rows[0], 'Inspect')!;
  const compareA = findButton(rows[0], 'Compare')!;
  const compareB = findButton(rows[1], 'Compare')!;

  // 1. Clicking Compare with no run inspected opens guided single-run comparison immediately.
  compareA.click();
  await eventually(() => {
    const comparison = target.querySelector('[data-testid="eval-run-comparison"]');
    expect(comparison).not.toBeNull();
    expect(comparison?.textContent).toContain('Run A · Support Golden Set');
    expect(comparison?.querySelector('[data-testid="eval-comparison-empty-slot"]')).not.toBeNull();
  });
  expect(compareA.getAttribute('aria-pressed')).toBe('true');

  // Clicking the pressed Compare button toggles it off.
  compareA.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-run-comparison"]')).toBeNull());
  expect(compareA.getAttribute('aria-pressed')).toBe('false');

  // 2. Starting from Compare on Run A, clicking Compare on Run B fills Run B and renders side-by-side comparison.
  compareA.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-comparison-empty-slot"]')).not.toBeNull());
  compareB.click();
  await eventually(() => {
    const comparison = target.querySelector('[data-testid="eval-run-comparison"]');
    expect(comparison?.querySelector('[data-testid="eval-comparison-empty-slot"]')).toBeNull();
    expect(comparison?.textContent).toContain('Run A · Support Golden Set');
    expect(comparison?.textContent).toContain('Run B · Support Golden Set');
    expect(target.querySelector('[data-testid="eval-run-detail"]')).not.toBeNull();
  });
  expect(inspectA.getAttribute('aria-pressed')).toBe('true');
  expect(compareA.disabled).toBe(true);
  expect(compareB.getAttribute('aria-pressed')).toBe('true');

  // 3. Clear comparison dismisses the comparison card and restores focus to Run B's Compare button.
  const clearBtn = findButton(target.querySelector('[data-testid="eval-run-comparison"]')!, 'Clear comparison')!;
  clearBtn.focus();
  clearBtn.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-run-comparison"]')).toBeNull());
  await eventually(() => expect(document.activeElement).toBe(compareB));
  expect(compareB.getAttribute('aria-pressed')).toBe('false');

  // 4. Close button dismisses the detail card and restores focus to Run A's Inspect button.
  const closeBtn = findButton(target.querySelector('[data-testid="eval-run-detail"]')!, 'Close')!;
  closeBtn.focus();
  closeBtn.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-run-detail"]')).toBeNull());
  await eventually(() => expect(document.activeElement).toBe(inspectA));
  expect(inspectA.getAttribute('aria-pressed')).toBe('false');
  expect(compareA.disabled).toBe(false);

  // 5. Clicking Inspect twice toggles the detail card open and then closed.
  inspectA.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-run-detail"]')).not.toBeNull());
  expect(inspectA.getAttribute('aria-pressed')).toBe('true');
  expect(compareA.disabled).toBe(true);

  inspectA.click();
  await eventually(() => expect(target.querySelector('[data-testid="eval-run-detail"]')).toBeNull());
  expect(inspectA.getAttribute('aria-pressed')).toBe('false');
  expect(compareA.disabled).toBe(false);
});

it('auto-polls queued and running evaluations, pauses/resumes on demand, resets pause on launch, and stops when complete', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const baseRun = {
    id: 'run-live-1111',
    dataset_id: 'cases',
    revision_id: 'revision-a',
    route_slug: 'support',
    total_items: 2,
    completed_items: 0,
    passed_items: 0,
    estimated_cost_usd: 0
  };

  let runPollStep = 0;
  let listCalls = 0;
  let detailCalls = 0;
  let launchedRunCount = 0;

  serve(
    routes({
      'GET /api/v1/routes': { items: [{ slug: 'support', state: 'active', project_id: 'project' }] },
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 2 }] },
      'GET /api/v1/evals/runs': () => {
        listCalls += 1;
        if (launchedRunCount === 0) {
          return { items: [] };
        }
        const currentId = `run-live-${launchedRunCount}`;
        if (runPollStep === 0) {
          return { items: [{ ...baseRun, id: currentId, status: 'queued' }] };
        }
        if (runPollStep === 1) {
          return {
            items: [
              {
                ...baseRun,
                id: currentId,
                status: 'running',
                completed_items: 1,
                passed_items: 1,
                estimated_cost_usd: 0.002
              }
            ]
          };
        }
        return {
          items: [
            {
              ...baseRun,
              id: currentId,
              status: 'completed',
              completed_items: 2,
              passed_items: 2,
              estimated_cost_usd: 0.004
            }
          ]
        };
      },
      'POST /api/v1/evals/runs': () => {
        launchedRunCount += 1;
        runPollStep = 0;
        return { ...baseRun, id: `run-live-${launchedRunCount}`, status: 'queued' };
      },
      'GET /api/v1/evals/runs/*': (_req, [id]) => {
        detailCalls += 1;
        if (runPollStep === 0) {
          return { ...baseRun, id, status: 'queued', results: [] };
        }
        if (runPollStep === 1) {
          return {
            ...baseRun,
            id,
            status: 'running',
            completed_items: 1,
            passed_items: 1,
            estimated_cost_usd: 0.002,
            results: [
              {
                id: 'res-1',
                status: 'passed',
                latency_ms: 120,
                expected_output: 'ok',
                output_text: 'ok',
                grader_results: []
              }
            ]
          };
        }
        return {
          ...baseRun,
          id,
          status: 'completed',
          completed_items: 2,
          passed_items: 2,
          estimated_cost_usd: 0.004,
          results: [
            {
              id: 'res-1',
              status: 'passed',
              latency_ms: 120,
              expected_output: 'ok',
              output_text: 'ok',
              grader_results: []
            },
            {
              id: 'res-2',
              status: 'passed',
              latency_ms: 110,
              expected_output: 'done',
              output_text: 'done',
              grader_results: []
            }
          ]
        };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptEvalPanel,
    { publication: basePublication, revisions: twoRevisions, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Run evaluation')?.disabled).toBe(false));
  expect(target.querySelector('[data-testid="eval-polling-status"]')).toBeNull();
  expect(findButton(target, 'Pause')).toBeUndefined();

  // Launch a queued run: auto-polling indicator and live queued progress banner appear immediately.
  clickButton(target, 'Run evaluation');
  await eventually(() => {
    expect(target.querySelector('[data-testid="eval-polling-status"]')?.textContent).toContain(
      'Auto-refreshing every 3s'
    );
    expect(target.querySelector('[data-testid="eval-run-progress"]')?.textContent).toContain('Evaluation is queued');
  });
  expect(detailCalls).toBe(1);

  // Advance 3s: both runs list and inspected run detail update automatically to running with 1 result.
  runPollStep = 1;
  await vi.advanceTimersByTimeAsync(EVAL_RUN_POLL_INTERVAL_MS);
  await eventually(() => {
    expect(target.querySelector('[data-testid="eval-run-progress"]')?.textContent).toContain(
      'Evaluation is running — 1 of 2 items completed.'
    );
    expect(target.querySelectorAll('[data-testid="eval-run-detail"] .result-card')).toHaveLength(1);
  });
  const listCallsBeforePause = listCalls;
  const detailCallsBeforePause = detailCalls;

  // Clicking Pause halts interval fetches and shows paused copy without aria-pressed.
  const pauseBtn = findButton(target, 'Pause')!;
  expect(pauseBtn.hasAttribute('aria-pressed')).toBe(false);
  pauseBtn.click();
  await eventually(() => {
    expect(target.querySelector('[data-testid="eval-polling-status"]')?.textContent).toContain('Auto-refresh paused');
    expect(findButton(target, 'Resume')).toBeDefined();
  });

  await vi.advanceTimersByTimeAsync(EVAL_RUN_POLL_INTERVAL_MS * 2);
  expect(listCalls).toBe(listCallsBeforePause);
  expect(detailCalls).toBe(detailCallsBeforePause);

  // Manual Refresh run still fetches while paused.
  clickButton(target.querySelector('[data-testid="eval-run-detail"]')!, 'Refresh run');
  await eventually(() => expect(detailCalls).toBe(detailCallsBeforePause + 1));

  // Clicking Resume restarts polling; when run completes, polling stops and focus moves from Pause to Refresh.
  clickButton(target, 'Resume');
  const resumedPauseBtn = findButton(target, 'Pause')!;
  const runsRefreshBtn = target.querySelector<HTMLButtonElement>('[data-runs-refresh]')!;
  resumedPauseBtn.focus();
  expect(document.activeElement).toBe(resumedPauseBtn);

  runPollStep = 2;
  await vi.advanceTimersByTimeAsync(EVAL_RUN_POLL_INTERVAL_MS);
  await eventually(() => {
    expect(target.querySelector('[data-testid="eval-polling-status"]')).toBeNull();
    expect(target.querySelector('[data-testid="eval-run-progress"]')).toBeNull();
    expect(target.querySelectorAll('[data-testid="eval-run-detail"] .result-card')).toHaveLength(2);
  });
  expect(document.activeElement).toBe(runsRefreshBtn);

  const settledListCalls = listCalls;
  const settledDetailCalls = detailCalls;
  await vi.advanceTimersByTimeAsync(EVAL_RUN_POLL_INTERVAL_MS * 2);
  expect(listCalls).toBe(settledListCalls);
  expect(detailCalls).toBe(settledDetailCalls);

  // Launching a new run while paused resets pause and resumes polling automatically.
  clickButton(target, 'Run evaluation');
  await eventually(() => expect(findButton(target, 'Pause')).toBeDefined());
  clickButton(target, 'Pause');
  await eventually(() => expect(findButton(target, 'Resume')).toBeDefined());
  clickButton(target, 'Run evaluation');
  await eventually(() => {
    expect(findButton(target, 'Pause')).toBeDefined();
    expect(target.querySelector('[data-testid="eval-polling-status"]')?.textContent).toContain(
      'Auto-refreshing every 3s'
    );
  });
});
