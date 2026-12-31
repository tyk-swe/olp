import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountState,
  mountWithState,
  reportedError,
  setFieldValue
} from '#test/mount.js';
import SaveToDatasetDialog from './SaveToDatasetDialog.svelte';

const samplePayload = {
  request_id: 'req-123',
  request_body: JSON.stringify({ messages: [{ role: 'user', content: 'Hello world' }] }),
  response_body: JSON.stringify({ choices: [{ message: { role: 'assistant', content: 'Hi there!' } }] })
};

describe('SaveToDatasetDialog', () => {
  it('links DatasetTargetFields validation errors, renders required legend, and clears errors on edit', async () => {
    serve(
      routes({
        'GET /api/v1/requests/req-123/payload': () => json(samplePayload),
        'GET /api/v1/evals/datasets': () => json({ items: [] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-1', name: 'Core' }], next_cursor: null })
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveToDatasetDialog,
      { requestId: 'req-123', onClose: () => {} },
      { attach: true }
    );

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
        'GET /api/v1/requests/req-123/payload': () => json(samplePayload),
        'GET /api/v1/evals/datasets': () => json({ items: [{ id: 'ds-1', name: 'Existing', item_count: 1 }] }),
        'GET /api/v1/projects': () => json({ items: [], next_cursor: null }),
        'POST /api/v1/evals/datasets/ds-1/items': () => json({ detail: 'Server unavailable' }, 500)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveToDatasetDialog,
      { requestId: 'req-123', onClose: () => {} },
      { attach: true }
    );

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-1'));
    clickButton(target, 'Save test case');

    await eventually(() => expect(target.querySelector('.callout')?.textContent).toContain('Server unavailable'));
  });
  it('replaces out-of-project selectedDatasetId when projectId resolves asynchronously', async () => {
    const props = $state({ projectId: '', requestId: 'req-123', onClose: () => {} });

    serve(
      routes({
        'GET /api/v1/requests/req-123/payload': () => json(samplePayload),
        'GET /api/v1/evals/datasets': (request: Request) => {
          const projectId = new URL(request.url).searchParams.get('project_id');
          if (projectId === 'proj-b') {
            return json({ items: [{ id: 'ds-b', project_id: 'proj-b', name: 'Project B Eval', item_count: 4 }] });
          }
          if (projectId === 'proj-c') {
            return json({ items: [] });
          }
          return json({
            items: [
              { id: 'ds-a', project_id: 'proj-a', name: 'Project A Eval', item_count: 2 },
              { id: 'ds-b', project_id: 'proj-b', name: 'Project B Eval', item_count: 4 }
            ]
          });
        },
        'GET /api/v1/projects': () =>
          json({
            items: [
              { id: 'proj-a', name: 'Alpha' },
              { id: 'proj-b', name: 'Beta' }
            ],
            next_cursor: null
          })
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target, value: component } = mountState(
      ({ target }) => mount(SaveToDatasetDialog, { target, props, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const select = findControl(target, 'Target dataset', HTMLSelectElement);
      expect(select.value).toBe('ds-a');
      const labels = [...select.options].map((option) => option.textContent?.trim());
      expect(labels).toContain('Alpha / Project A Eval (2 items)');
      expect(labels).toContain('Beta / Project B Eval (4 items)');
    });

    props.projectId = 'proj-b';
    flushSync();

    await eventually(() => {
      const select = findControl(target, 'Target dataset', HTMLSelectElement);
      expect(select.value).toBe('ds-b');
      const labels = [...select.options].map((option) => option.textContent?.trim());
      expect(labels).toContain('Project B Eval (4 items)');
      expect(labels).not.toContain('Alpha / Project A Eval (2 items)');
    });

    props.projectId = 'proj-c';
    flushSync();

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe(''));
  });

  it('shows project-prefixed dataset labels without dataset-creation permission when projectId is empty', async () => {
    serve(
      routes({
        'GET /api/v1/requests/req-123/payload': () => json(samplePayload),
        'GET /api/v1/evals/datasets': () =>
          json({ items: [{ id: 'ds-a', project_id: 'proj-a', name: 'Support Eval', item_count: 6 }] }),
        'GET /api/v1/projects': () => json({ items: [{ id: 'proj-a', name: 'Alpha' }], next_cursor: null })
      }),
      ['read', 'usage', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveToDatasetDialog,
      { projectId: '', requestId: 'req-123', onClose: () => {} },
      { attach: true }
    );

    await eventually(() => {
      const select = findControl(target, 'Target dataset', HTMLSelectElement);
      const labels = [...select.options].map((option) => option.textContent?.trim());
      expect(labels).toContain('Alpha / Support Eval (6 items)');
    });
  });

  it('recovers from getRequestPayload failure via inline Retry button and submits', async () => {
    let payloadAttempts = 0;
    let savedDatasetId = '';
    let closed = false;

    serve(
      routes({
        'GET /api/v1/requests/req-123/payload': () => {
          payloadAttempts += 1;
          if (payloadAttempts === 1) {
            return json({ detail: 'Payload store timeout.' }, 504);
          }
          return json(samplePayload);
        },
        'GET /api/v1/evals/datasets': () =>
          json({ items: [{ id: 'ds-a', project_id: 'proj-a', name: 'Support Eval', item_count: 2 }] }),
        'POST /api/v1/evals/datasets/ds-a/items': () => json({ id: 'item-1' }, 201)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveToDatasetDialog,
      {
        projectId: 'proj-a',
        requestId: 'req-123',
        onSaved: (id) => (savedDatasetId = id),
        onClose: () => (closed = true)
      },
      { attach: true }
    );

    await eventually(() => {
      expect(target.querySelector('.callout.danger')?.textContent).toContain('Payload store timeout.');
      expect(findButton(target, 'Save test case')?.disabled).toBe(true);
    });

    clickButton(target, 'Retry');

    await eventually(() => {
      expect(target.querySelector('.callout.danger')).toBeNull();
      expect(findButton(target, 'Save test case')?.disabled).toBe(false);
    });

    clickButton(target, 'Save test case');

    await eventually(() => {
      expect(savedDatasetId).toBe('ds-a');
      expect(closed).toBe(true);
    });
    expect(payloadAttempts).toBe(2);
  });

  it('recovers from listEvalDatasets failure via inline Retry button and submits', async () => {
    let datasetAttempts = 0;
    let closed = false;

    serve(
      routes({
        'GET /api/v1/requests/req-123/payload': () => json(samplePayload),
        'GET /api/v1/evals/datasets': () => {
          datasetAttempts += 1;
          if (datasetAttempts === 1) {
            return json({ detail: 'Dataset listing unavailable.' }, 503);
          }
          return json({ items: [{ id: 'ds-a', project_id: 'proj-a', name: 'Support Eval', item_count: 2 }] });
        },
        'POST /api/v1/evals/datasets/ds-a/items': () => json({ id: 'item-1' }, 201)
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target } = mountWithState(
      SaveToDatasetDialog,
      { projectId: 'proj-a', requestId: 'req-123', onClose: () => (closed = true) },
      { attach: true }
    );

    await eventually(() => {
      expect(target.querySelector('.callout.danger')?.textContent).toContain('Dataset listing unavailable.');
      expect(findButton(target, 'Save test case')?.disabled).toBe(true);
    });

    clickButton(target, 'Retry');

    await eventually(() => {
      expect(target.querySelector('.callout.danger')).toBeNull();
      expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-a');
      expect(findButton(target, 'Save test case')?.disabled).toBe(false);
    });

    clickButton(target, 'Save test case');

    await eventually(() => expect(closed).toBe(true));
    expect(datasetAttempts).toBe(2);
  });
});
