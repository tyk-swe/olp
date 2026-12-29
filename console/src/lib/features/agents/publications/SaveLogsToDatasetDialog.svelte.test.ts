import { describe, expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState } from '#test/mount.js';
import SaveLogsToDatasetDialog from './SaveLogsToDatasetDialog.svelte';

describe('SaveLogsToDatasetDialog', () => {
  it('submits active Request Explorer filters and max_items to from-logs endpoint', async () => {
    const payloads: Array<Record<string, unknown>> = [];
    let closed = false;
    let savedResult: { created_count: number; skipped_count: number; item_count: number } | null = null;

    serve(
      routes({
        'GET /api/v1/evals/datasets': () => json({ items: [{ id: 'ds-errors', name: 'Prod Errors', item_count: 5 }] }),
        'GET /api/v1/projects': () => json({ items: [], next_cursor: null }),
        'POST /api/v1/evals/datasets/ds-errors/items/from-logs': async (request: Request) => {
          payloads.push((await request.json()) as Record<string, unknown>);
          return json({ created_count: 4, skipped_count: 2, item_count: 9 }, 200);
        }
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveLogsToDatasetDialog,
      {
        filters: {
          route: 'support-chat',
          status_class: 'errors',
          guardrail_id: 'pii-check',
          guardrail_outcome: 'blocked'
        },
        onSaved: (res) => (savedResult = res),
        onClose: () => (closed = true)
      },
      { attach: true }
    );

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-errors'));

    const maxInput = findControl(target, 'Max items (1–500)', HTMLInputElement);
    maxInput.value = '25';
    maxInput.dispatchEvent(new Event('input', { bubbles: true }));

    clickButton(target, 'Save to dataset');

    await eventually(() => expect(payloads).toHaveLength(1));
    expect(payloads[0]).toEqual({
      max_items: 25,
      filters: {
        route: 'support-chat',
        status_class: 'errors',
        guardrail_id: 'pii-check',
        guardrail_outcome: 'blocked'
      }
    });
    expect(savedResult).toEqual({ created_count: 4, skipped_count: 2, item_count: 9 });
    expect(closed).toBe(true);
  });
});
