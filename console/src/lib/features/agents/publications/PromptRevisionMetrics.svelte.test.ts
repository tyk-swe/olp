import { expect, it, vi } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import type { Publication } from './publicationApi.js';
import PromptRevisionMetrics from './PromptRevisionMetrics.svelte';

const basePublication: Publication = {
  id: 'prompt-1',
  revision_id: 'rev-11111111',
  project_id: 'proj-1',
  kind: 'prompt',
  name: 'Support',
  retired: false,
  etag: '"etag-1"',
  labels: {
    production: [{ revision_id: 'rev-11111111', weight: 50 }],
    staging: [{ revision_id: 'rev-11111111', weight: 50 }]
  },
  draft: { name: 'Support', project_id: 'proj-1' }
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

it('aborts prior getPromptMetrics requests on rapid labelFilter and windowDays changes and renders the latest selection', async () => {
  const requests: { url: URL; signal: AbortSignal; gate: ReturnType<typeof deferred<object>> }[] = [];

  serve(
    routes({
      'GET /api/v1/prompts/prompt-1/metrics': (request) => {
        const gate = deferred<object>();
        requests.push({ url: new URL(request.url), signal: request.signal, gate });
        return gate.promise;
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptRevisionMetrics,
    { publication: basePublication, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(requests).toHaveLength(1));
  const first = requests[0];

  const labelSelect = target.querySelector<HTMLSelectElement>('[aria-label="Filter metrics by label"]')!;
  const windowSelect = target.querySelector<HTMLSelectElement>('[aria-label="Metrics time window"]')!;

  setFieldValue(labelSelect, 'production');
  await eventually(() => expect(requests).toHaveLength(2));
  expect(first.signal.aborted).toBe(true);

  const second = requests[1];
  setFieldValue(windowSelect, '30');
  await eventually(() => expect(requests).toHaveLength(3));
  expect(second.signal.aborted).toBe(true);

  const third = requests[2];
  expect(third.url.searchParams.get('label')).toBe('production');
  expect(third.signal.aborted).toBe(false);

  // Resolve the latest request first, then resolve an older superseded request to confirm it cannot overwrite.
  third.gate.resolve({
    items: [
      {
        revision_id: 'rev-33333333',
        label: 'production',
        requests: 420,
        errors: 0,
        error_rate: 0,
        mean_latency_ms: 120,
        p95_latency_ms: 210,
        input_tokens: 1000,
        output_tokens: 500,
        estimated_cost: 0.12
      }
    ]
  });

  await eventually(() => {
    expect(target.textContent).toContain('rev-3333');
    expect(target.textContent).toContain('420');
  });

  first.gate.resolve({
    items: [
      {
        revision_id: 'rev-stale000',
        label: 'staging',
        requests: 999,
        errors: 0,
        error_rate: 0,
        mean_latency_ms: 90,
        p95_latency_ms: 100,
        input_tokens: 10,
        output_tokens: 10,
        estimated_cost: 0.01
      }
    ]
  });

  await Promise.resolve();
  expect(target.textContent).toContain('rev-3333');
  expect(target.textContent).not.toContain('rev-stal');
});

it('scopes Promote 100% busy state to revision:label and shows a dismissible danger callout without unmounting QueryTable on promote failure', async () => {
  const promoteGate = deferred<Response>();

  serve(
    routes({
      'GET /api/v1/prompts/prompt-1/metrics': {
        items: [
          {
            revision_id: 'rev-11111111',
            label: 'production',
            requests: 100,
            errors: 1,
            error_rate: 0.01,
            mean_latency_ms: 100,
            p95_latency_ms: 180,
            input_tokens: 500,
            output_tokens: 200,
            estimated_cost: 0.05
          },
          {
            revision_id: 'rev-11111111',
            label: 'staging',
            requests: 50,
            errors: 0,
            error_rate: 0,
            mean_latency_ms: 95,
            p95_latency_ms: 150,
            input_tokens: 250,
            output_tokens: 100,
            estimated_cost: 0.02
          }
        ]
      },
      'PUT /api/v1/prompts/prompt-1/labels/staging': () => promoteGate.promise
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptRevisionMetrics,
    { publication: basePublication, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));

  const rows = target.querySelectorAll('tbody tr');
  const prodPromote = findButton(rows[0], 'Promote 100%')!;
  const stagingPromote = findButton(rows[1], 'Promote 100%')!;

  stagingPromote.click();
  await eventually(() => expect(stagingPromote.getAttribute('aria-busy')).toBe('true'));
  expect(prodPromote.getAttribute('aria-busy')).not.toBe('true');
  expect(prodPromote.disabled).toBe(true);

  promoteGate.resolve(problem(409, 'Precondition failed'));

  await eventually(() => {
    const alert = target.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('Precondition failed');
  });

  // Table stays mounted with both rows intact.
  expect(target.querySelectorAll('tbody tr')).toHaveLength(2);
  expect(target.textContent).toContain('rev-1111');

  // Error callout is dismissible.
  findButton(target, 'Dismiss')!.focus();
  clickButton(target, 'Dismiss');
  await eventually(() => expect(document.activeElement).toBe(findButton(target, 'Refresh')));
  expect(target.querySelector('[role="alert"]')).toBeNull();
  expect(target.querySelectorAll('tbody tr')).toHaveLength(2);
});

it('keeps previously loaded metrics visible with a retry control when a background refresh fails', async () => {
  let attempt = 0;

  serve(
    routes({
      'GET /api/v1/prompts/prompt-1/metrics': () => {
        attempt += 1;
        if (attempt === 2) return problem(503, 'Metrics store unavailable');
        return {
          items: [
            {
              revision_id: 'rev-11111111',
              label: 'production',
              requests: 250,
              errors: 0,
              error_rate: 0,
              mean_latency_ms: 110,
              p95_latency_ms: 190,
              input_tokens: 800,
              output_tokens: 400,
              estimated_cost: 0.08
            }
          ]
        };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    PromptRevisionMetrics,
    { publication: basePublication, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('250'));

  clickButton(target, 'Refresh');
  await eventually(() => {
    expect(target.textContent).toContain('Metrics store unavailable');
    expect(findButton(target, 'Retry')).toBeTruthy();
  });

  // Previously loaded row remains visible.
  expect(target.textContent).toContain('250');

  // Retry recovers cleanly.
  clickButton(target, 'Retry');
  await eventually(() => expect(target.textContent).not.toContain('Metrics store unavailable'));
  expect(target.textContent).toContain('250');
});
