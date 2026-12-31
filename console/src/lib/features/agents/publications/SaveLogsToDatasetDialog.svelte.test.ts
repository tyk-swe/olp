import { describe, expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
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
});
