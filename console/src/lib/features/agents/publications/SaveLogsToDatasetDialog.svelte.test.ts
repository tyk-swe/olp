import { describe, expect, it } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import { evalKeys } from './evalApi.js';
import SaveLogsToDatasetDialog from './SaveLogsToDatasetDialog.svelte';

describe('SaveLogsToDatasetDialog', () => {
  it('submits active Request Explorer filters and max_items to from-logs endpoint and displays active filter chips', async () => {
    toasts.clear();
    const payloads: Array<Record<string, unknown>> = [];
    let closed = false;
    let savedResult: { created_count: number; skipped_count: number; item_count: number } | null = null;

    serve(
      routes({
        'GET /api/v1/evals/datasets': () =>
          json({ items: [{ id: 'ds-errors', project_id: 'proj-alpha', name: 'Prod Errors', item_count: 5 }] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-alpha', name: 'Alpha' }], next_cursor: null }),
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

    const filterSection = target.querySelector('section[aria-label="Active request filters"]');
    expect(filterSection?.textContent).toContain('Route: support-chat');
    expect(filterSection?.textContent).toContain('Status: errors');
    expect(filterSection?.textContent).toContain('Guardrail: pii-check');
    expect(filterSection?.textContent).toContain('Guardrail outcome: blocked');

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-errors'));

    const maxInput = findControl(target, 'Max items (1–500)', HTMLInputElement);
    setFieldValue(maxInput, '25');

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
    expect(toasts.items.some((item) => item.message.includes('Saved 4 requests'))).toBe(true);
  });

  it('shows empty-filter note and project-prefixed dataset labels without dataset-creation permission', async () => {
    serve(
      routes({
        'GET /api/v1/evals/datasets': () =>
          json({
            items: [
              { id: 'ds-alpha', project_id: 'proj-alpha', name: 'Support Eval', item_count: 3 },
              { id: 'ds-beta', project_id: 'proj-beta', name: 'Billing Eval', item_count: 7 }
            ]
          }),
        'GET /api/v1/projects': () =>
          json({
            items: [
              { id: 'proj-alpha', name: 'Alpha' },
              { id: 'proj-beta', name: 'Beta' }
            ],
            next_cursor: null
          })
      }),
      ['read', 'usage', 'read_payloads']
    );

    const { target } = mountWithState(SaveLogsToDatasetDialog, { filters: {}, onClose: () => {} }, { attach: true });

    const filterSection = target.querySelector('section[aria-label="Active request filters"]');
    expect(filterSection?.textContent).toContain(
      'No filters active — all requests in the dataset project are in scope.'
    );

    await eventually(() => {
      const select = findControl(target, 'Target dataset', HTMLSelectElement);
      const labels = [...select.options].map((option) => option.textContent?.trim());
      expect(labels).toContain('Alpha / Support Eval (3 items)');
      expect(labels).toContain('Beta / Billing Eval (7 items)');
    });
  });

  it('keeps dialog open with warning callout and no toast when created_count is 0', async () => {
    toasts.clear();
    let closed = false;
    let savedCalled = false;

    serve(
      routes({
        'GET /api/v1/evals/datasets': () =>
          json({
            items: [
              { id: 'ds-alpha', project_id: 'proj-alpha', name: 'Alpha Eval', item_count: 1 },
              { id: 'ds-beta', project_id: 'proj-beta', name: 'Beta Eval', item_count: 2 }
            ]
          }),
        'GET /api/v1/projects': () =>
          json({
            items: [
              { id: 'proj-alpha', name: 'Alpha' },
              { id: 'proj-beta', name: 'Beta' }
            ],
            next_cursor: null
          }),
        'POST /api/v1/evals/datasets/ds-alpha/items/from-logs': () =>
          json({ created_count: 0, skipped_count: 3, item_count: 1 }, 200)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveLogsToDatasetDialog,
      { filters: { route: 'support-chat' }, onSaved: () => (savedCalled = true), onClose: () => (closed = true) },
      { attach: true }
    );

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-alpha'));

    clickButton(target, 'Save to dataset');

    await eventually(() => {
      const warning = target.querySelector('.callout.warning');
      expect(warning?.textContent).toContain('Saved 0 requests');
      expect(warning?.textContent).toContain('3 requests skipped');
      expect(warning?.textContent).toContain('project Alpha');
    });

    expect(closed).toBe(false);
    expect(savedCalled).toBe(false);
    expect(toasts.items).toHaveLength(0);
  });

  it('names the dataset project in the zero-save warning of a project-scoped log view', async () => {
    serve(
      routes({
        'GET /api/v1/evals/datasets': () =>
          json({ items: [{ id: 'ds-alpha', project_id: 'proj-alpha', name: 'Alpha Eval', item_count: 1 }] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-alpha', name: 'Alpha' }], next_cursor: null }),
        'POST /api/v1/evals/datasets/ds-alpha/items/from-logs': () =>
          json({ created_count: 0, skipped_count: 0, item_count: 1 }, 200)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveLogsToDatasetDialog,
      { filters: { project_id: 'proj-alpha' }, onClose: () => {} },
      { attach: true }
    );
    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-alpha'));
    clickButton(target, 'Save to dataset');

    await eventually(() => expect(target.querySelector('.callout.warning')?.textContent).toContain('project Alpha'));
  });

  it('shows inline retry on dataset load failure, disables submit until recovered, and submits after retry', async () => {
    toasts.clear();
    let datasetAttempts = 0;
    let closed = false;

    serve(
      routes({
        'GET /api/v1/evals/datasets': () => {
          datasetAttempts += 1;
          if (datasetAttempts === 1) {
            return json({ detail: 'Eval service temporarily unavailable.' }, 503);
          }
          return json({ items: [{ id: 'ds-recovered', project_id: 'proj-alpha', name: 'Recovered', item_count: 2 }] });
        },
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-alpha', name: 'Alpha' }], next_cursor: null }),
        'POST /api/v1/evals/datasets/ds-recovered/items/from-logs': () =>
          json({ created_count: 2, skipped_count: 0, item_count: 4 }, 200)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveLogsToDatasetDialog,
      { filters: { route: 'support-chat' }, onClose: () => (closed = true) },
      { attach: true }
    );

    await eventually(() => {
      const danger = target.querySelector('.callout.danger');
      expect(danger?.textContent).toContain('Eval service temporarily unavailable.');
      expect(findButton(target, 'Save to dataset')?.disabled).toBe(true);
    });

    clickButton(target, 'Retry');

    await eventually(() => {
      expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-recovered');
      expect(findButton(target, 'Save to dataset')?.disabled).toBe(false);
    });

    clickButton(target, 'Save to dataset');

    await eventually(() => expect(closed).toBe(true));
    expect(datasetAttempts).toBe(2);
  });

  it('links per-field validation errors, renders required legend, and clears errors on edit', async () => {
    serve(
      routes({
        'GET /api/v1/evals/datasets': () => json({ items: [] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-1', name: 'Core' }], next_cursor: null })
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(SaveLogsToDatasetDialog, { filters: {}, onClose: () => {} }, { attach: true });

    await eventually(() => expect(findControl(target, 'Project', HTMLSelectElement).value).toBe('proj-1'));

    expect(target.textContent).toContain('Fields marked with * are required.');
    expect(target.querySelector('form')?.hasAttribute('novalidate')).toBe(true);

    const projectSelect = findControl(target, 'Project', HTMLSelectElement);
    const nameInput = findControl(target, 'New dataset name', HTMLInputElement);
    const maxInput = findControl(target, 'Max items (1–500)', HTMLInputElement);

    expect(projectSelect.required).toBe(true);
    expect(nameInput.required).toBe(true);
    expect(maxInput.required).toBe(true);

    setFieldValue(projectSelect, '', 'change');
    setFieldValue(maxInput, '0');

    clickButton(target, 'Save to dataset');

    await eventually(() => {
      expect(reportedError(projectSelect)).toBe('Choose a project before creating a new dataset.');
      expect(reportedError(nameInput)).toBe('Choose an existing dataset or enter a new dataset name.');
      expect(reportedError(maxInput)).toBe('Max items must be an integer between 1 and 500.');
    });
    expect(target.querySelector('.callout')).toBeNull();
    expect(document.activeElement).toBe(projectSelect);

    setFieldValue(projectSelect, 'proj-1', 'change');
    expect(reportedError(projectSelect)).toBeUndefined();
    expect(projectSelect.getAttribute('aria-invalid')).toBeNull();

    setFieldValue(nameInput, 'Regression cases');
    expect(reportedError(nameInput)).toBeUndefined();
    expect(nameInput.getAttribute('aria-invalid')).toBeNull();

    setFieldValue(maxInput, '100');
    expect(reportedError(maxInput)).toBeUndefined();
    expect(maxInput.getAttribute('aria-invalid')).toBeNull();
  });

  it('requires Target dataset when the user cannot create datasets and reserves Callout for API errors', async () => {
    serve(
      routes({
        'GET /api/v1/evals/datasets': () => json({ items: [] }),
        'POST /api/v1/evals/datasets/ds-1/items/from-logs': () => json({ detail: 'Backend error' }, 500)
      }),
      ['read', 'usage', 'read_payloads']
    );

    const { target } = mountWithState(SaveLogsToDatasetDialog, { filters: {}, onClose: () => {} }, { attach: true });

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement)).toBeTruthy());

    const datasetSelect = findControl(target, 'Target dataset', HTMLSelectElement);
    expect(datasetSelect.required).toBe(true);

    clickButton(target, 'Save to dataset');

    await eventually(() => expect(reportedError(datasetSelect)).toBe('Choose a target dataset.'));
    expect(target.querySelector('.callout')).toBeNull();
  });

  it('syncs scoped and unscoped dataset caches when creating a new dataset from logs', async () => {
    toasts.clear();
    let closed = false;
    const existing = { id: 'ds-alpha', project_id: 'proj-alpha', name: 'Alpha Eval', item_count: 1 };
    const created = { id: 'ds-logs-new', project_id: 'proj-alpha', name: 'Log Regression', item_count: 0 };

    serve(
      routes({
        'GET /api/v1/evals/datasets': () => json({ items: [] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-alpha', name: 'Alpha' }], next_cursor: null }),
        'POST /api/v1/evals/datasets': () => json(created, 201),
        'POST /api/v1/evals/datasets/ds-logs-new/items/from-logs': () =>
          json({ created_count: 3, skipped_count: 0, item_count: 3 }, 200)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target, client } = mountWithState(
      SaveLogsToDatasetDialog,
      { filters: { route: 'support-chat' }, onClose: () => (closed = true) },
      {
        attach: true,
        configureClient: (queryClient) => {
          queryClient.setQueryData(evalKeys.datasets('proj-alpha'), { items: [existing] });
        }
      }
    );

    await eventually(() => expect(findControl(target, 'Project', HTMLSelectElement).value).toBe('proj-alpha'));
    setFieldValue(findControl(target, 'New dataset name', HTMLInputElement), 'Log Regression');
    clickButton(target, 'Save to dataset');

    await eventually(() => expect(closed).toBe(true));
    expect(client.getQueryData<{ items: Array<{ id: string }> }>(evalKeys.datasets('proj-alpha'))?.items[0]?.id).toBe(
      'ds-logs-new'
    );
    expect(client.getQueryData<{ items: Array<{ id: string }> }>(evalKeys.datasets())?.items[0]?.id).toBe(
      'ds-logs-new'
    );
    expect(client.getQueryState(evalKeys.datasets('proj-alpha'))?.isInvalidated).toBe(true);
    expect(client.getQueryState(evalKeys.datasets())?.isInvalidated).toBe(true);
  });
});
