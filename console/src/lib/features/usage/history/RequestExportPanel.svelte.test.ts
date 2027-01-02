import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountState } from '#test/mount.js';
import { type CreateRequestExportRequest } from './api.js';
import RequestExportPanel from './RequestExportPanel.svelte';

const baseRestrictions = {
  denied_fields: ['end_user_digest'],
  can_read_payloads: false,
  payload_fields: ['input', 'output', 'tool_calls', 'messages'],
  formats: {
    csv: ['request_id', 'route', 'status_code', 'end_user_digest'],
    eval_record: ['request_id', 'route', 'input', 'output'],
    openai_messages: ['request_id', 'route', 'messages']
  }
};

describe('RequestExportPanel', () => {
  it('displays denied-field and payload restrictions and starts an async export with selected columns', async () => {
    const createdJob = {
      id: 'exp-1',
      format: 'csv',
      filters: { route: '/v1/chat/completions' },
      requested_fields: ['request_id', 'status_code'],
      effective_fields: ['request_id', 'status_code'],
      status: 'queued',
      row_count: 0,
      max_rows: 50000,
      cancel_requested: false,
      created_at: '2026-04-01T12:00:00Z',
      updated_at: '2026-04-01T12:00:00Z'
    };

    const receivedBodies: CreateRequestExportRequest[] = [];
    serve(
      routes({
        'GET /api/v1/request-exports/field-restrictions': () => baseRestrictions,
        'GET /api/v1/request-exports': () => ({ items: [] }),
        'POST /api/v1/request-exports': async (request) => {
          receivedBodies.push((await request.json()) as CreateRequestExportRequest);
          return createdJob;
        }
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(RequestExportPanel, {
        target,
        props: {
          filters: {
            route: '/v1/chat/completions',
            status_code: 429,
            attribution: ['team=payments=ops', 'env'],
            attribution_match: 'any'
          }
        },
        context: getAllContexts()
      })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('Columns (3 of 3 permitted selected)');
      expect(target.textContent).toContain('Restricted');
    });

    const checkboxes = [...target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
    const deniedBox = checkboxes.find((cb) => cb.parentElement?.textContent?.includes('end_user_digest'));
    expect(deniedBox?.disabled).toBe(true);
    expect(deniedBox?.checked).toBe(false);

    // Uncheck `route` so only `request_id` and `status_code` are requested.
    const routeBox = checkboxes.find((cb) => cb.parentElement?.textContent?.includes('route'));
    expect(routeBox?.checked).toBe(true);
    routeBox!.checked = false;
    routeBox!.dispatchEvent(new Event('change', { bubbles: true }));

    await eventually(() => {
      expect(target.textContent).toContain('Columns (2 of 3 permitted selected)');
    });

    clickButton(target, 'Start async export');

    await eventually(() => {
      expect(receivedBodies).toHaveLength(1);
      expect(target.textContent).toContain('queued');
    });

    const [receivedBody] = receivedBodies;
    expect(receivedBody).toMatchObject({ format: 'csv', fields: ['request_id', 'status_code'] });
    expect(receivedBody?.filters).toMatchObject({
      route: '/v1/chat/completions',
      status_code: 429,
      attributions: [{ key: 'team', value: 'payments=ops' }, { key: 'env' }],
      attribution_match: 'any'
    });
    expect(receivedBody?.filters).not.toHaveProperty('attribution');
  });

  it('keeps a newly created job and keeps polling when an older list request answers late', async () => {
    const job = (id: string, status: string) => ({
      id,
      format: 'csv',
      filters: {},
      effective_fields: ['request_id'],
      status,
      row_count: 0,
      max_rows: 50000,
      cancel_requested: false,
      created_at: '2026-04-01T12:00:00Z',
      updated_at: '2026-04-01T12:00:00Z'
    });
    const staleList = Promise.withResolvers<Response>();
    let lists = 0;
    serve(
      routes({
        'GET /api/v1/request-exports/field-restrictions': () => baseRestrictions,
        'GET /api/v1/request-exports': () =>
          ++lists === 1 ? { items: [job('exp-old', 'running')] } : staleList.promise,
        'POST /api/v1/request-exports': () => job('exp-new', 'queued')
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(RequestExportPanel, { target, props: { filters: {} }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));
    await eventually(() => expect(target.textContent).toContain('running'));

    clickButton(target, 'Refresh');
    await eventually(() => expect(lists).toBe(2));
    clickButton(target, 'Start async export');
    await eventually(() => expect(target.textContent).toContain('queued'));

    staleList.resolve(Response.json({ items: [job('exp-old', 'completed')] }));
    await eventually(() => expect(findButton(target, 'Refresh')?.hasAttribute('aria-busy')).toBe(false));

    expect(target.textContent).toContain('queued');
    expect(target.textContent).toContain('Polling live');
  });

  it('polls running export jobs, supports cancelling active jobs, and exposes download when completed', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });

    let jobState: Record<string, unknown> = {
      id: 'exp-2',
      format: 'jsonl',
      jsonl_format: 'eval_record',
      filters: {},
      effective_fields: ['request_id', 'route'],
      status: 'running',
      row_count: 1200,
      max_rows: 50000,
      cancel_requested: false,
      created_at: '2026-04-01T12:00:00Z',
      updated_at: '2026-04-01T12:00:05Z'
    };

    const listSpy = vi.fn(() => ({ items: [jobState] }));
    const cancelSpy = vi.fn(() => {
      jobState = { ...jobState, cancel_requested: true };
      return jobState;
    });

    serve(
      routes({
        'GET /api/v1/request-exports/field-restrictions': () => baseRestrictions,
        'GET /api/v1/request-exports': listSpy,
        'POST /api/v1/request-exports/exp-2/cancel': cancelSpy
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(RequestExportPanel, { target, props: { filters: {} }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('running');
      expect(target.textContent).toContain('1,200');
      expect(target.textContent).toContain('Polling live');
    });

    clickButton(target, 'Cancel');
    await eventually(() => {
      expect(cancelSpy).toHaveBeenCalledTimes(1);
      expect(target.textContent).toContain('Cancelling');
    });

    // Simulate job completing on next poll tick.
    jobState = {
      ...jobState,
      status: 'completed',
      row_count: 2500,
      cancel_requested: false,
      artifact_filename: 'olp-requests-exp-2.jsonl.gz',
      expires_at: '2026-04-02T12:00:00Z'
    };

    await vi.advanceTimersByTimeAsync(2500);

    await eventually(() => {
      expect(target.textContent).toContain('completed');
      expect(target.textContent).toContain('2,500');
      expect(findButton(target, 'Download')).not.toBeNull();
    });
  });
});
