import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import RunDetailPage from './RunDetailPage.svelte';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));
vi.mock('$app/state', () => ({ page: { url: new URL('http://console.test/activity/runs/run-1') } }));

const TRACE_ID = '11112222333344445555666677778888';

describe('RunDetailPage linked spans waterfall', () => {
  it('renders nested parent-child OTLP spans in waterfall view and toggles back to table view', async () => {
    serve(
      routes({
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-1', name: 'Platform' }], next_cursor: null }),
        'GET /api/v1/api-keys': () => json({ items: [{ id: 'key-1', name: 'Agent Key' }], next_cursor: null }),
        'GET /api/v1/agent-runs/run-1': () =>
          json({
            id: 'run-1',
            api_key_id: 'key-1',
            project_id: 'proj-1',
            revision_id: null,
            route_revision_id: null,
            created_at: '2026-01-01T12:00:00Z',
            steps: [],
            approvals: []
          }),
        'GET /api/v1/agent-runs/run-1/spans': () =>
          json({
            items: [
              {
                id: 'sp-root',
                trace_id: TRACE_ID,
                span_id: 'aaaaaaaaaaaaaaaa',
                parent_span_id: null,
                attempt_id: null,
                started_nanos: '1767268800000000000',
                ended_nanos: '1767268800600000000',
                category: 'invoke_agent',
                status: 1,
                received_at: '2026-01-01T12:00:01Z'
              },
              {
                id: 'sp-child',
                trace_id: TRACE_ID,
                span_id: 'bbbbbbbbbbbbbbbb',
                parent_span_id: 'aaaaaaaaaaaaaaaa',
                attempt_id: 'att-1',
                started_nanos: '1767268800100000000',
                ended_nanos: '1767268800400000000',
                category: 'execute_tool',
                status: 2,
                received_at: '2026-01-01T12:00:01Z'
              }
            ],
            next_cursor: null
          })
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(RunDetailPage, { target, props: { runID: 'run-1' }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
    });

    const childRow = target.querySelector('[data-node-id="sp-child"]');
    expect(childRow?.getAttribute('data-depth')).toBe('1');
    expect(childRow?.classList.contains('error-row')).toBe(true);

    // Toggle to Table view.
    const tableRadio = target.querySelector<HTMLInputElement>('input[name="run_spans_view"][value="table"]');
    expect(tableRadio).not.toBeNull();
    flushSync(() => {
      tableRadio!.checked = true;
      tableRadio!.dispatchEvent(new Event('change', { bubbles: true }));
    });

    await eventually(() => {
      expect(target.querySelector('.waterfall-row')).toBeNull();
      expect(target.querySelector(`a[href="/traces/${TRACE_ID}"]`)).not.toBeNull();
    });
  });
});
