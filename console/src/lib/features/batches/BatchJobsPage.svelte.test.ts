import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import BatchJobsPage from './BatchJobsPage.svelte';
import { batchJobUrl } from './batchJobListState.js';
import type { BatchJob } from './api.js';

const gotoMock = vi.hoisted(() => vi.fn());
let currentUrl = $state(new URL('http://console.test/batch-jobs'));

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return currentUrl;
    }
  }
}));
vi.mock('$app/navigation', () => ({ goto: gotoMock }));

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

it('formats last_error_class in plain status-sync copy on batch job detail', async () => {
  const erroredJob: BatchJob = {
    ...sampleJob,
    id: '55555555-5555-5555-5555-555555555555',
    state: 'failed',
    last_error_class: 'upstream_rate_limit',
    output_file_id: null,
    error_file_id: null
  };
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === `/api/v1/batch-jobs/${erroredJob.id}`) {
        return json(erroredJob);
      }
      return json({ title: 'not found' }, 404);
    },
    ['read']
  );

  const listState = $state(batchJobUrl.state(new URLSearchParams()));
  const { target } = mountWithState(BatchJobsPage, { jobId: erroredJob.id, listState }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('The latest status sync reported: Upstream rate limit.');
  });
  expect(target.textContent).not.toContain('reconciliation pass');
  expect(target.textContent).not.toContain('upstream_rate_limit');
});
