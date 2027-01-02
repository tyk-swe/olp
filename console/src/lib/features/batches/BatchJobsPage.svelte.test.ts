import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { json, problem, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountState,
  mountWithState,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import BatchJobsPage from './BatchJobsPage.svelte';
import BatchJobDetailRoute from '../../../routes/(console)/batch-jobs/[jobId]/+page.svelte';
import { batchJobList, batchJobUrl } from './batchJobListState.js';
import { batchJobKeys, type BatchJob } from './api.js';

const gotoMock = vi.hoisted(() => vi.fn());
const confirmActionMock = vi.hoisted(() => vi.fn(async () => true));
let currentUrl = $state(new URL('http://console.test/batch-jobs'));
let currentParams = $state<{ jobId?: string }>({});

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return currentUrl;
    },
    get params() {
      return currentParams;
    }
  }
}));
vi.mock('$app/navigation', () => ({ goto: gotoMock }));
vi.mock('#lib/components/confirm.js', () => ({ confirmAction: confirmActionMock }));

const sampleJob: BatchJob = {
  id: '11111111-1111-1111-1111-111111111111',
  resource_id: 'batch_11111111111111111111111111111111',
  kind: 'batch',
  adapter: 'openai',
  surface: 'openai',
  line_operation: 'generation',
  api_key_id: '22222222-2222-2222-2222-222222222222',
  api_key_name: 'prod-batch-key',
  route: 'gpt-4o-batch',
  provider_id: '33333333-3333-3333-3333-333333333333',
  provider_name: 'OpenAI Prod',
  upstream_id: 'batch_abc123',
  upstream_model: 'gpt-4o-mini',
  state: 'completed',
  settlement_state: 'closed',
  counts: { expected: 10, settled: 10, uncertain: 0, succeeded: 8, errored: 2, cancelled: 0, expired: 0 },
  last_error_class: null,
  input_file_id: 'file-in-1',
  output_file_id: 'file-out-1',
  error_file_id: 'file-err-1',
  parent_job_id: null,
  retry_job_ids: [],
  guardrail_summary: {
    phase: 'input',
    action: 'drop_line',
    scanned_lines: 10,
    flagged_lines: 1,
    dropped_lines: 1,
    redacted_lines: 0,
    blocked_lines: 0,
    sample_triggers: [
      {
        line_number: 4,
        custom_id: 'req-4',
        guardrail_id: 'pii-check',
        revision_id: 'rev-1',
        phase: 'input',
        outcome: 'dropped',
        categories: ['pii']
      }
    ]
  },
  cancellable: false,
  retryable: true,
  expires_at: null,
  close_after: '2026-12-26T00:00:00Z',
  closed_at: '2026-12-25T23:00:00Z',
  created_at: '2026-12-25T22:00:00Z',
  updated_at: '2026-12-25T23:00:00Z'
};

it('renders batch jobs list with counts and guardrail status', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/batch-jobs') {
        return json({ items: [sampleJob], next_cursor: null });
      }
      if (
        url.pathname === '/api/v1/routes' ||
        url.pathname === '/api/v1/api-keys' ||
        url.pathname === '/api/v1/providers'
      ) {
        return json({ items: [] });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  const { target } = mountWithState(BatchJobsPage, { listState }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('gpt-4o-batch');
    expect(target.textContent).toContain('OpenAI Prod');
    expect(target.textContent).toContain('8 ok');
    expect(target.textContent).toContain('2 err');
    expect(target.textContent).toContain('1 flagged');
  });
});

it('renders batch job detail, bounded preview, and guardrails tab', async () => {
  const previewCalled = vi.fn();
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === `/api/v1/batch-jobs/${sampleJob.id}`) {
        return json(sampleJob);
      }
      if (url.pathname === `/api/v1/batch-jobs/${sampleJob.id}/preview`) {
        previewCalled(url.searchParams.get('stream'));
        return json({
          stream: url.searchParams.get('stream') ?? 'output',
          truncated: false,
          lines: [
            {
              line_number: 1,
              custom_id: 'req-1',
              status_code: 200,
              error_code: null,
              excerpt: 'Hello from batch output',
              redacted: false
            }
          ]
        });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read', 'configure']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  const { target } = mountWithState(BatchJobsPage, { jobId: sampleJob.id, listState }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('gpt-4o-batch');
    expect(target.textContent).toContain('Hello from batch output');
    expect(target.textContent).toContain('Retry failed lines');
  });
  expect(previewCalled).toHaveBeenCalledWith('output');

  const streamButtons = Array.from(
    target.querySelectorAll<HTMLButtonElement>('[role="group"][aria-label="Preview stream"] button')
  );
  const outputButton = streamButtons.find((btn) => btn.textContent?.includes('Output stream'));
  const errorButton = streamButtons.find((btn) => btn.textContent?.includes('Error stream'));
  expect(outputButton?.getAttribute('aria-pressed')).toBe('true');
  expect(errorButton?.getAttribute('aria-pressed')).toBe('false');

  errorButton?.click();
  flushSync();
  await eventually(() => {
    expect(previewCalled).toHaveBeenCalledWith('error');
  });
  expect(outputButton?.getAttribute('aria-pressed')).toBe('false');
  expect(errorButton?.getAttribute('aria-pressed')).toBe('true');

  const tabs = Array.from(target.querySelectorAll<HTMLButtonElement>('button[role="tab"]'));
  expect(tabs).toHaveLength(3);
  const [previewTab, guardrailsTab, settlementTab] = tabs;

  const expectActiveTab = (active: HTMLButtonElement) => {
    const panel = target.querySelector<HTMLElement>('[role="tabpanel"]');
    expect(panel).not.toBeNull();
    expect(panel?.id).toBeTruthy();
    expect(panel?.getAttribute('aria-labelledby')).toBe(active.id);
    expect(panel?.getAttribute('tabindex')).toBe('0');
    for (const tab of tabs) {
      expect(tab.id).toBeTruthy();
      const isSelected = tab === active;
      expect(tab.getAttribute('aria-selected')).toBe(String(isSelected));
      expect(tab.getAttribute('tabindex')).toBe(isSelected ? '0' : '-1');
      expect(tab.getAttribute('aria-controls')).toBe(isSelected ? panel?.id : null);
    }
  };

  expectActiveTab(previewTab);

  // ArrowRight moves from preview -> guardrails
  previewTab.focus();
  const arrowRight = new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true, cancelable: true });
  previewTab.dispatchEvent(arrowRight);
  flushSync();
  expect(arrowRight.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(guardrailsTab);
  expectActiveTab(guardrailsTab);

  await eventually(() => {
    expect(target.textContent).toContain('pii-check');
    expect(target.textContent).toContain('Drop line');
  });

  // End jumps to settlement
  const endKey = new KeyboardEvent('keydown', { key: 'End', bubbles: true, cancelable: true });
  guardrailsTab.dispatchEvent(endKey);
  flushSync();
  expect(endKey.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(settlementTab);
  expectActiveTab(settlementTab);

  // ArrowRight wraps from settlement -> preview
  const wrapRight = new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true, cancelable: true });
  settlementTab.dispatchEvent(wrapRight);
  flushSync();
  expect(wrapRight.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(previewTab);
  expectActiveTab(previewTab);

  // ArrowLeft wraps from preview -> settlement
  const wrapLeft = new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true, cancelable: true });
  previewTab.dispatchEvent(wrapLeft);
  flushSync();
  expect(wrapLeft.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(settlementTab);
  expectActiveTab(settlementTab);

  // Home jumps back to preview
  const homeKey = new KeyboardEvent('keydown', { key: 'Home', bubbles: true, cancelable: true });
  settlementTab.dispatchEvent(homeKey);
  flushSync();
  expect(homeKey.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(previewTab);
  expectActiveTab(previewTab);
});

it('updates aria-pressed when preview stream falls back to error stream', async () => {
  const errorOnlyJob: BatchJob = {
    ...sampleJob,
    id: '44444444-4444-4444-4444-444444444444',
    output_file_id: null,
    error_file_id: 'file-err-only'
  };
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === `/api/v1/batch-jobs/${errorOnlyJob.id}`) {
        return json(errorOnlyJob);
      }
      if (url.pathname === `/api/v1/batch-jobs/${errorOnlyJob.id}/preview`) {
        return json({ stream: 'error', truncated: false, lines: [] });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  const { target } = mountWithState(BatchJobsPage, { jobId: errorOnlyJob.id, listState }, { attach: true });

  await eventually(() => {
    const streamButtons = Array.from(
      target.querySelectorAll<HTMLButtonElement>('[role="group"][aria-label="Preview stream"] button')
    );
    const outputButton = streamButtons.find((btn) => btn.textContent?.includes('Output stream'));
    const errorButton = streamButtons.find((btn) => btn.textContent?.includes('Error stream'));
    expect(outputButton?.disabled).toBe(true);
    expect(outputButton?.getAttribute('aria-pressed')).toBe('false');
    expect(errorButton?.disabled).toBe(false);
    expect(errorButton?.getAttribute('aria-pressed')).toBe('true');
  });
});

it('announces batch job filter counts and restored counts through the QueryTable live status region', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/batch-jobs') {
        const stateFilter = url.searchParams.get('state');
        if (stateFilter === 'failed') {
          return json({ items: [], next_cursor: null });
        }
        return json({ items: [sampleJob], next_cursor: null });
      }
      if (
        url.pathname === '/api/v1/routes' ||
        url.pathname === '/api/v1/api-keys' ||
        url.pathname === '/api/v1/providers'
      ) {
        return json({ items: [] });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  currentUrl = new URL('http://console.test/batch-jobs');
  gotoMock.mockImplementation(async (href: string) => {
    const nextUrl = new URL(href, 'http://console.test');
    currentUrl = nextUrl;
    Object.assign(listState, batchJobUrl.state(nextUrl.searchParams));
  });
  const { target } = mountWithState(BatchJobsPage, { listState }, { attach: true });

  await eventually(() => expect(target.textContent).toContain('gpt-4o-batch'));
  const status = target.querySelector('.job-results p.sr-only[role="status"]');
  expect(status).not.toBeNull();
  expect(status?.textContent).toBe('');

  const stateSelect = findControl(target, 'State', HTMLSelectElement);
  setFieldValue(stateSelect, 'completed');
  submitForm(target);
  await eventually(() => expect(status?.textContent).toBe('1 matching batch job'));

  setFieldValue(stateSelect, 'failed');
  submitForm(target);
  await eventually(() => expect(status?.textContent).toBe('No matching batch jobs'));

  findButton(target, 'Clear')?.click();
  flushSync();
  await eventually(() => expect(status?.textContent).toBe('1 batch job'));
});

it('formats batch job error classes in plain status-sync language', async () => {
  const failedJob: BatchJob = {
    ...sampleJob,
    id: '55555555-5555-5555-5555-555555555555',
    state: 'failed',
    last_error_class: 'invalid_api_key',
    output_file_id: null,
    error_file_id: null
  };
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === `/api/v1/batch-jobs/${failedJob.id}`) {
        return json(failedJob);
      }
      return json({ title: 'not found' }, 404);
    },
    ['read']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  const { target } = mountWithState(BatchJobsPage, { jobId: failedJob.id, listState }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Invalid API key');
    expect(target.textContent).toContain('The latest status sync reported: Invalid API key.');
  });
  expect(target.textContent).not.toContain('reconciliation pass');
  expect(target.textContent).not.toContain('invalid_api_key');
});

it('scopes in-flight refresh and cancel cache writes to the captured targetJobId when jobId changes', async () => {
  const jobA: BatchJob = {
    ...sampleJob,
    id: 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa',
    route: 'batch-route-a',
    state: 'in_progress',
    cancellable: true
  };
  const jobB: BatchJob = {
    ...sampleJob,
    id: 'bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb',
    route: 'batch-route-b',
    state: 'completed',
    cancellable: false
  };

  let resolveRefresh!: (response: Response) => void;
  let resolveCancel!: (response: Response) => void;
  const refreshCalled = vi.fn();
  const cancelCalled = vi.fn();

  serve(
    (request) => {
      const url = new URL(request.url);
      if (request.method === 'GET' && url.pathname === `/api/v1/batch-jobs/${jobA.id}`) return json(jobA);
      if (request.method === 'GET' && url.pathname === `/api/v1/batch-jobs/${jobB.id}`) return json(jobB);
      if (request.method === 'GET' && url.pathname.endsWith('/preview')) {
        return json({ stream: 'output', truncated: false, lines: [] });
      }
      if (request.method === 'POST' && url.pathname === `/api/v1/batch-jobs/${jobA.id}/refresh`) {
        refreshCalled();
        return new Promise<Response>((resolve) => {
          resolveRefresh = resolve;
        });
      }
      if (request.method === 'POST' && url.pathname === `/api/v1/batch-jobs/${jobA.id}/cancel`) {
        cancelCalled();
        return new Promise<Response>((resolve) => {
          resolveCancel = resolve;
        });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read', 'configure']
  );

  const props = $state({ jobId: jobA.id, listState: batchJobUrl.state(new URLSearchParams()) });
  const { target, client } = mountWithState(BatchJobsPage, props, { attach: true });

  await eventually(() => expect(target.textContent).toContain('batch-route-a'));

  // Start refresh on jobA, switch jobId to jobB before it resolves.
  clickButton(target, 'Refresh status');
  await eventually(() => expect(refreshCalled).toHaveBeenCalledTimes(1));

  props.jobId = jobB.id;
  flushSync();
  await eventually(() => expect(target.textContent).toContain('batch-route-b'));

  const updatedJobA: BatchJob = { ...jobA, state: 'finalizing' };
  resolveRefresh(json(updatedJobA));
  await eventually(() => {
    expect(client.getQueryData<BatchJob>(batchJobKeys.detail(jobA.id))?.state).toBe('finalizing');
  });
  expect(client.getQueryData<BatchJob>(batchJobKeys.detail(jobB.id))?.id).toBe(jobB.id);
  expect(client.getQueryData<BatchJob>(batchJobKeys.detail(jobB.id))?.route).toBe('batch-route-b');

  // Switch back to jobA, start cancel, switch to jobB before cancel resolves.
  props.jobId = jobA.id;
  flushSync();
  await eventually(() => expect(findButton(target, 'Cancel batch')).toBeDefined());

  confirmActionMock.mockResolvedValueOnce(true);
  clickButton(target, 'Cancel batch');
  await eventually(() => expect(cancelCalled).toHaveBeenCalledTimes(1));

  props.jobId = jobB.id;
  flushSync();
  await eventually(() => expect(target.textContent).toContain('batch-route-b'));

  const cancelledJobA: BatchJob = { ...jobA, state: 'cancelling' };
  resolveCancel(json(cancelledJobA));
  await eventually(() => {
    expect(client.getQueryData<BatchJob>(batchJobKeys.detail(jobA.id))?.state).toBe('cancelling');
  });
  expect(client.getQueryData<BatchJob>(batchJobKeys.detail(jobB.id))?.id).toBe(jobB.id);
  expect(client.getQueryData<BatchJob>(batchJobKeys.detail(jobB.id))?.state).toBe('completed');
});

it('remounts batch detail route on jobId change, clearing action errors, cancelling in-flight refresh, and preserving listState', async () => {
  const parentJob: BatchJob = {
    ...sampleJob,
    id: '11111111-aaaa-1111-aaaa-111111111111',
    route: 'parent-batch-route',
    retry_job_ids: ['22222222-bbbb-2222-bbbb-222222222222']
  };
  const retryJob: BatchJob = {
    ...sampleJob,
    id: '22222222-bbbb-2222-bbbb-222222222222',
    route: 'retry-batch-route',
    parent_job_id: parentJob.id
  };

  let resolveInFlightRefresh!: (response: Response) => void;
  let refreshCount = 0;

  serve(
    (request) => {
      const url = new URL(request.url);
      if (request.method === 'GET' && url.pathname === `/api/v1/batch-jobs/${parentJob.id}`) return json(parentJob);
      if (request.method === 'GET' && url.pathname === `/api/v1/batch-jobs/${retryJob.id}`) return json(retryJob);
      if (request.method === 'GET' && url.pathname.endsWith('/preview')) {
        return json({ stream: 'output', truncated: false, lines: [] });
      }
      if (request.method === 'POST' && url.pathname === `/api/v1/batch-jobs/${parentJob.id}/refresh`) {
        refreshCount += 1;
        if (refreshCount === 1) return problem(502, 'Upstream batch refresh failed');
        return new Promise<Response>((resolve) => {
          resolveInFlightRefresh = resolve;
        });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read', 'configure']
  );

  currentUrl = new URL(`http://console.test/batch-jobs/${parentJob.id}`);
  currentParams = { jobId: parentJob.id };

  const { target, client, value } = mountState(
    ({ target }) => {
      batchJobList.init(() => (currentParams.jobId ? `/${currentParams.jobId}` : ''));
      const sharedListState = batchJobList.get();
      sharedListState.route = 'preserved-filter';
      const component = mount(BatchJobDetailRoute, { target, context: getAllContexts() });
      return { sharedListState, component };
    },
    { attach: true }
  );
  onTestFinished(() => unmount(value.component));

  await eventually(() => expect(target.textContent).toContain('parent-batch-route'));

  // Trigger a failing refresh to display an actionError banner.
  clickButton(target, 'Refresh status');
  await eventually(() => expect(target.textContent).toContain('Upstream batch refresh failed'));

  // Start a second in-flight refresh, then navigate to the linked retry job before it resolves.
  clickButton(target, 'Refresh status');
  await eventually(() => expect(refreshCount).toBe(2));

  currentUrl = new URL(`http://console.test/batch-jobs/${retryJob.id}`);
  currentParams = { jobId: retryJob.id };
  flushSync();

  await eventually(() => expect(target.textContent).toContain('retry-batch-route'));
  expect(target.textContent).not.toContain('Upstream batch refresh failed');

  // Resolving the prior in-flight refresh after remount must not overwrite retryJob's cache entry.
  resolveInFlightRefresh(json({ ...parentJob, route: 'stale-parent-payload' }));
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(client.getQueryData<BatchJob>(batchJobKeys.detail(retryJob.id))?.route).toBe('retry-batch-route');
  expect(value.sharedListState.route).toBe('preserved-filter');
});

it('clears action errors, ignores late failures, and resets detail tab and settlement drafts on jobId change', async () => {
  const jobA: BatchJob = {
    ...sampleJob,
    id: 'aaaaaaaa-1111-1111-1111-aaaaaaaaaaaa',
    resource_id: 'batch_res_a',
    route: 'batch-route-a',
    state: 'in_progress'
  };
  const jobB: BatchJob = {
    ...sampleJob,
    id: 'bbbbbbbb-2222-2222-2222-bbbbbbbbbbbb',
    resource_id: 'batch_res_b',
    route: 'batch-route-b',
    state: 'completed'
  };

  let resolveLateFailure!: (response: Response) => void;
  let refreshCount = 0;

  serve(
    (request) => {
      const url = new URL(request.url);
      if (request.method === 'GET' && url.pathname === `/api/v1/batch-jobs/${jobA.id}`) return json(jobA);
      if (request.method === 'GET' && url.pathname === `/api/v1/batch-jobs/${jobB.id}`) return json(jobB);
      if (request.method === 'GET' && url.pathname.endsWith('/preview')) {
        return json({ stream: 'output', truncated: false, lines: [] });
      }
      if (request.method === 'POST' && url.pathname === `/api/v1/batch-jobs/${jobA.id}/refresh`) {
        refreshCount += 1;
        if (refreshCount === 1) return problem(502, 'Job A refresh failed');
        return new Promise<Response>((resolve) => {
          resolveLateFailure = resolve;
        });
      }
      return json({ title: 'not found' }, 404);
    },
    ['read', 'configure', 'settings']
  );

  const props = $state({ jobId: jobA.id, listState: batchJobUrl.state(new URLSearchParams()) });
  const { target, client } = mountWithState(BatchJobsPage, props, { attach: true });

  await eventually(() => expect(target.textContent).toContain('batch-route-a'));

  // Trigger a failing refresh on jobA so actionError is displayed.
  clickButton(target, 'Refresh status');
  await eventually(() => expect(target.textContent).toContain('Job A refresh failed'));

  // Switch to Billing settlement tab and enter draft hint and evidence.
  const settlementTabA = Array.from(target.querySelectorAll<HTMLButtonElement>('button[role="tab"]')).find((btn) =>
    btn.textContent?.includes('Billing settlement')
  );
  settlementTabA?.click();
  flushSync();

  const hintInputA = findControl(target, 'Upstream resource hint (optional)', HTMLInputElement);
  const evidenceInputA = findControl(target, 'Verified usage evidence', HTMLTextAreaElement);
  setFieldValue(hintInputA, 'upstream-hint-a');
  setFieldValue(evidenceInputA, '{"draft":"a"}');
  expect(hintInputA.value).toBe('upstream-hint-a');
  expect(evidenceInputA.value).toBe('{"draft":"a"}');

  // Polling refetch of the same job must preserve active settlement drafts.
  client.setQueryData(batchJobKeys.detail(jobA.id), { ...jobA, updated_at: '2026-12-25T23:05:00Z' });
  flushSync();
  expect(findControl(target, 'Upstream resource hint (optional)', HTMLInputElement).value).toBe('upstream-hint-a');
  expect(findControl(target, 'Verified usage evidence', HTMLTextAreaElement).value).toBe('{"draft":"a"}');

  // Start a second refresh on jobA that will fail after switching to jobB.
  clickButton(target, 'Refresh status');
  await eventually(() => expect(refreshCount).toBe(2));

  // Switch jobId to jobB without remounting BatchJobsPage.
  props.jobId = jobB.id;
  flushSync();
  await eventually(() => expect(target.textContent).toContain('batch-route-b'));

  // Previous action error is cleared and detail tab resets to Output & error preview.
  expect(target.textContent).not.toContain('Job A refresh failed');
  const tabsB = Array.from(target.querySelectorAll<HTMLButtonElement>('button[role="tab"]'));
  expect(tabsB[0]?.getAttribute('aria-selected')).toBe('true');

  // Late failure from jobA must stay hidden on jobB.
  resolveLateFailure(problem(502, 'Late job A failure'));
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(target.textContent).not.toContain('Late job A failure');

  // Switching to Billing settlement on jobB shows fresh empty settlement controls for jobB.
  const settlementTabB = tabsB.find((btn) => btn.textContent?.includes('Billing settlement'));
  settlementTabB?.click();
  flushSync();
  expect(target.textContent).toContain('batch_res_b');
  expect(findControl(target, 'Upstream resource hint (optional)', HTMLInputElement).value).toBe('');
  expect(findControl(target, 'Verified usage evidence', HTMLTextAreaElement).value).toBe('');
});

it('replays one retry key until the retry is accepted or closed as uncertain', async () => {
  const parentJob: BatchJob = { ...sampleJob, id: '66666666-6666-6666-6666-666666666666' };
  const child: BatchJob = { ...sampleJob, id: '77777777-7777-7777-7777-777777777777', parent_job_id: parentJob.id };
  const unresolved: BatchJob = { ...child, upstream_id: '', state: 'submitting', settlement_state: 'submitting' };
  const replies = [
    () => problem(502, 'The retry outcome is unknown.'),
    () => json(unresolved),
    () => json(child),
    () => json(unresolved, 201),
    () => json({ ...unresolved, settlement_state: 'uncertain' }),
    () => json(child, 201)
  ];
  const keys: string[] = [];
  let parentReads = 0;
  gotoMock.mockReset();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'POST' && path === `/api/v1/batch-jobs/${parentJob.id}/retry`) {
        keys.push(request.headers.get('Idempotency-Key') ?? '');
        return replies[keys.length - 1]();
      }
      if (path === `/api/v1/batch-jobs/${parentJob.id}`) {
        parentReads += 1;
        return json(parentJob);
      }
      return json({ items: [], lines: [] });
    },
    ['read', 'configure']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  const { target } = mountWithState(BatchJobsPage, { jobId: parentJob.id, listState }, { attach: true });
  const retry = () =>
    eventually(() => {
      expect(findButton(target, 'Retry failed lines')?.disabled).toBe(false);
      clickButton(target, 'Retry failed lines');
    });

  await retry();
  await eventually(() => expect(target.textContent).toContain('The retry outcome is unknown.'));
  await eventually(() => expect(parentReads).toBeGreaterThan(1));
  for (const navigations of [1, 2, 3, 4, 5]) {
    await retry();
    await eventually(() => expect(gotoMock).toHaveBeenCalledTimes(navigations));
  }

  expect(keys[1]).toBe(keys[0]);
  expect(keys[2]).toBe(keys[0]);
  expect(keys[3]).not.toBe(keys[0]);
  expect(keys[4]).toBe(keys[3]);
  expect(keys[5]).not.toBe(keys[3]);
});

it('replays an unresolved retry key after a page reload', async () => {
  const keys: string[] = [];
  const retry = async () => {
    // Fresh module instances are what a reload leaves behind.
    vi.resetModules();
    const transport = await import('#lib/session/test/transport.js');
    transport.serve(
      (request) => {
        keys.push(request.headers.get('Idempotency-Key') ?? '');
        return transport.problem(502, 'The retry outcome is unknown.');
      },
      ['read', 'configure']
    );
    const { retryBatchJobFailedLines } = await import('./api.js');
    await expect(retryBatchJobFailedLines('88888888-8888-8888-8888-888888888888')).rejects.toThrow();
  };

  await retry();
  await retry();

  expect(keys).toHaveLength(2);
  expect(keys[1]).toBe(keys[0]);
});
