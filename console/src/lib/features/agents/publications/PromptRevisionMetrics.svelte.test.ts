import { expect, it, vi } from 'vitest';
import { ApiProblem } from '#lib/management/http.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import PromptRevisionMetrics from './PromptRevisionMetrics.svelte';
import { getPromptMetrics, setPromptLabelSplit, type PromptMetricsReport, type Publication } from './publicationApi.js';

vi.mock('./publicationApi.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./publicationApi.js')>();
  return { ...actual, getPromptMetrics: vi.fn(), setPromptLabelSplit: vi.fn() };
});

const publication: Publication = {
  id: '11111111-1111-4111-8111-111111111111',
  project_id: '22222222-2222-4222-8222-222222222222',
  kind: 'prompt',
  name: 'Support Prompt',
  etag: '"etag-1"',
  revision_id: 'aaaa1111-1111-4111-8111-111111111111',
  retired: false,
  draft: {
    project_id: '22222222-2222-4222-8222-222222222222',
    name: 'Support Prompt',
    prompt: {
      messages: [{ role: 'user', content: 'Hello' }],
      variable_schema: { type: 'object', properties: {}, required: [], additionalProperties: false }
    }
  },
  labels: {
    production: [{ revision_id: 'aaaa1111-1111-4111-8111-111111111111', weight: 50 }],
    staging: [{ revision_id: 'aaaa1111-1111-4111-8111-111111111111', weight: 50 }]
  }
};

function makeReport(items: PromptMetricsReport['items']): PromptMetricsReport {
  return { publication_id: publication.id, start: '2026-12-20T00:00:00Z', end: '2026-12-27T00:00:00Z', items };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

it('aborts prior getPromptMetrics requests on rapid filter changes and renders the latest selection', async () => {
  vi.mocked(getPromptMetrics).mockReset();

  const first = deferred<PromptMetricsReport>();
  const second = deferred<PromptMetricsReport>();
  const third = deferred<PromptMetricsReport>();
  const signals: Array<AbortSignal | undefined> = [];

  vi.mocked(getPromptMetrics)
    .mockImplementationOnce((_id, _query, signal) => {
      signals.push(signal);
      return first.promise;
    })
    .mockImplementationOnce((_id, _query, signal) => {
      signals.push(signal);
      return second.promise;
    })
    .mockImplementationOnce((_id, _query, signal) => {
      signals.push(signal);
      return third.promise;
    });

  const { target } = mountWithState(
    PromptRevisionMetrics,
    { publication, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(getPromptMetrics).toHaveBeenCalledTimes(1));

  const labelSelect = target.querySelector<HTMLSelectElement>('[aria-label="Filter metrics by label"]')!;
  const windowSelect = target.querySelector<HTMLSelectElement>('[aria-label="Metrics time window"]')!;

  setFieldValue(labelSelect, 'production');
  await eventually(() => expect(getPromptMetrics).toHaveBeenCalledTimes(2));
  expect(signals[0]?.aborted).toBe(true);

  setFieldValue(windowSelect, '30');
  await eventually(() => expect(getPromptMetrics).toHaveBeenCalledTimes(3));
  expect(signals[1]?.aborted).toBe(true);
  expect(signals[2]?.aborted).toBe(false);

  // Resolve latest first, then stale earlier responses
  third.resolve(
    makeReport([
      {
        revision_id: 'cccc3333-3333-4333-8333-333333333333',
        label: 'production',
        requests: 999,
        errors: 1,
        error_rate: 0.001,
        mean_latency_ms: 120,
        p95_latency_ms: 240,
        input_tokens: 1000,
        output_tokens: 500,
        estimated_cost: '0.12'
      }
    ])
  );
  first.resolve(
    makeReport([
      {
        revision_id: 'aaaa1111-1111-4111-8111-111111111111',
        label: 'staging',
        requests: 111,
        errors: 0,
        error_rate: 0,
        mean_latency_ms: 50,
        p95_latency_ms: 80,
        input_tokens: 100,
        output_tokens: 50,
        estimated_cost: '0.01'
      }
    ])
  );
  second.resolve(
    makeReport([
      {
        revision_id: 'bbbb2222-2222-4222-8222-222222222222',
        label: 'production',
        requests: 222,
        errors: 0,
        error_rate: 0,
        mean_latency_ms: 70,
        p95_latency_ms: 90,
        input_tokens: 200,
        output_tokens: 100,
        estimated_cost: '0.02'
      }
    ])
  );

  await eventually(() => expect(target.textContent).toContain('cccc3333'));
  expect(target.textContent).not.toContain('aaaa1111');
  expect(target.textContent).not.toContain('bbbb2222');
});

it('scopes Promote 100% busy state to revision+label and shows a dismissible callout without unmounting the table on error', async () => {
  vi.mocked(getPromptMetrics).mockReset();
  vi.mocked(setPromptLabelSplit).mockReset();

  vi.mocked(getPromptMetrics).mockResolvedValue(
    makeReport([
      {
        revision_id: 'aaaa1111-1111-4111-8111-111111111111',
        label: 'production',
        requests: 420,
        errors: 2,
        error_rate: 0.0047,
        mean_latency_ms: 110,
        p95_latency_ms: 210,
        input_tokens: 4000,
        output_tokens: 2000,
        estimated_cost: '0.25'
      },
      {
        revision_id: 'aaaa1111-1111-4111-8111-111111111111',
        label: 'staging',
        requests: 85,
        errors: 0,
        error_rate: 0,
        mean_latency_ms: 95,
        p95_latency_ms: 180,
        input_tokens: 800,
        output_tokens: 400,
        estimated_cost: '0.05'
      }
    ])
  );

  const promoteDeferred = deferred<Publication>();
  vi.mocked(setPromptLabelSplit).mockReturnValueOnce(promoteDeferred.promise);

  const { target } = mountWithState(
    PromptRevisionMetrics,
    { publication, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr').length).toBe(2));

  const rows = target.querySelectorAll('tbody tr');
  const prodButton = findButton(rows[0], 'Promote 100%')!;
  const stagingButton = findButton(rows[1], 'Promote 100%')!;

  prodButton.click();

  await eventually(() => expect(prodButton.getAttribute('aria-busy')).toBe('true'));
  expect(stagingButton.getAttribute('aria-busy')).toBeNull();
  expect(stagingButton.disabled).toBe(true);

  promoteDeferred.reject(
    new ApiProblem({ status: 409, title: 'Conflict', detail: 'Publication was modified concurrently.' })
  );

  await eventually(() => expect(target.textContent).toContain('Publication was modified concurrently.'));
  // Table remains mounted with both rows intact
  expect(target.querySelectorAll('tbody tr').length).toBe(2);
  expect(target.textContent).toContain('420');
  expect(target.textContent).toContain('85');

  // Error callout is dismissible
  clickButton(target, 'Dismiss');
  await eventually(() => expect(target.textContent).not.toContain('Publication was modified concurrently.'));
  expect(target.querySelectorAll('tbody tr').length).toBe(2);
});

it('keeps previously loaded metrics visible alongside a retry callout when refresh fails', async () => {
  vi.mocked(getPromptMetrics).mockReset();

  vi.mocked(getPromptMetrics)
    .mockResolvedValueOnce(
      makeReport([
        {
          revision_id: 'aaaa1111-1111-4111-8111-111111111111',
          label: 'production',
          requests: 310,
          errors: 0,
          error_rate: 0,
          mean_latency_ms: 100,
          p95_latency_ms: 190,
          input_tokens: 3000,
          output_tokens: 1500,
          estimated_cost: '0.15'
        }
      ])
    )
    .mockRejectedValueOnce(
      new ApiProblem({ status: 503, title: 'Service Unavailable', detail: 'Metrics store down.' })
    );

  const { target } = mountWithState(
    PromptRevisionMetrics,
    { publication, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('310'));

  clickButton(target, 'Refresh');
  await eventually(() => expect(target.textContent).toContain('Metrics store down.'));
  expect(target.textContent).toContain('310');
  expect(findButton(target, 'Retry')).toBeTruthy();
});
