import { expect, it } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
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
  await eventually(() => expect(target.textContent).toContain('No item results recorded yet.'));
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
