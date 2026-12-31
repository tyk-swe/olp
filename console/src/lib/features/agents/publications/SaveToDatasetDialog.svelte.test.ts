import { describe, expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import SaveToDatasetDialog from './SaveToDatasetDialog.svelte';

describe('SaveToDatasetDialog', () => {
  it('links DatasetTargetFields validation errors, renders required legend, and clears errors on edit', async () => {
    serve(
      routes({
        'GET /api/v1/requests/req-1/payload': () =>
          json({
            request_id: 'req-1',
            request_body: { messages: [{ role: 'user', content: 'Hello' }] },
            response_body: { choices: [{ message: { role: 'assistant', content: 'Hi' } }] }
          }),
        'GET /api/v1/evals/datasets': () => json({ items: [] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-1', name: 'Core' }], next_cursor: null })
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(SaveToDatasetDialog, { requestId: 'req-1', onClose: () => {} }, { attach: true });

    await eventually(() => expect(findControl(target, 'Project', HTMLSelectElement).value).toBe('proj-1'));

    expect(target.textContent).toContain('Fields marked with * are required.');
    expect(target.querySelector('form')?.hasAttribute('novalidate')).toBe(true);

    const projectSelect = findControl(target, 'Project', HTMLSelectElement);
    const nameInput = findControl(target, 'New dataset name', HTMLInputElement);

    expect(projectSelect.required).toBe(true);
    expect(nameInput.required).toBe(true);

    setFieldValue(projectSelect, '', 'change');
    clickButton(target, 'Save test case');

    await eventually(() => {
      expect(reportedError(projectSelect)).toBe('Choose a project before creating a new dataset.');
      expect(reportedError(nameInput)).toBe('Choose an existing dataset or enter a new dataset name.');
    });
    expect(target.querySelector('.callout')).toBeNull();
    expect(document.activeElement).toBe(projectSelect);

    setFieldValue(projectSelect, 'proj-1', 'change');
    expect(reportedError(projectSelect)).toBeUndefined();

    setFieldValue(nameInput, 'Support cases');
    expect(reportedError(nameInput)).toBeUndefined();
  });

  it('keeps Callout for API save failures', async () => {
    serve(
      routes({
        'GET /api/v1/requests/req-1/payload': () =>
          json({
            request_id: 'req-1',
            request_body: { messages: [{ role: 'user', content: 'Hello' }] },
            response_body: { choices: [{ message: { role: 'assistant', content: 'Hi' } }] }
          }),
        'GET /api/v1/evals/datasets': () => json({ items: [{ id: 'ds-1', name: 'Existing', item_count: 1 }] }),
        'GET /api/v1/projects': () => json({ items: [], next_cursor: null }),
        'POST /api/v1/evals/datasets/ds-1/items': () => json({ detail: 'Server unavailable' }, 500)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(SaveToDatasetDialog, { requestId: 'req-1', onClose: () => {} }, { attach: true });

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-1'));
    clickButton(target, 'Save test case');

    await eventually(() => expect(target.querySelector('.callout')?.textContent).toContain('Server unavailable'));
  });
});
