import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import BulkImportDatasetDialog from './BulkImportDatasetDialog.svelte';

function selectFile(input: HTMLInputElement, file: File) {
  Object.defineProperty(input, 'files', { configurable: true, value: [file] });
  input.dispatchEvent(new Event('change', { bubbles: true }));
}

describe('BulkImportDatasetDialog', () => {
  it('uses plain-language format labels without internal parser tokens and accepts .json files', () => {
    serve(routes({}), ['read', 'configure']);

    const { target } = mountWithState(
      BulkImportDatasetDialog,
      { datasetId: 'ds-1', datasetName: 'Support Cases', itemCount: 100, onImported: () => {}, onClose: () => {} },
      { attach: true }
    );

    const dialog = target.querySelector<HTMLElement>('[data-testid="bulk-import-dataset-dialog"]')!;
    const formatSelect = findControl(dialog, 'Format', HTMLSelectElement);
    const optionLabels = Array.from(formatSelect.options).map((opt) => opt.textContent ?? '');
    expect(optionLabels).toEqual(['JSONL (one JSON object per line)', 'CSV (table with header row)']);
    expect(dialog.textContent).not.toContain('eval_record');
    expect(dialog.textContent).not.toContain('openai_messages');
    expect(dialog.textContent).toContain('detected automatically');
    expect(dialog.textContent).toContain('Remaining capacity: 400 of 500 items');

    const fileInput = dialog.querySelector<HTMLInputElement>('#dataset-import-file')!;
    const acceptValues = (fileInput.getAttribute('accept') ?? '').split(',');
    expect(acceptValues).toContain('.json');
    expect(acceptValues).toContain('application/json');
    expect(acceptValues).toContain('.jsonl');
    expect(acceptValues).toContain('.ndjson');
    expect(acceptValues).toContain('.csv');
  });

  it('stores uploaded .json file in a detached summary card, warns when exceeding capacity, and clears back to paste mode', async () => {
    const payloads: Array<{ format?: string; content: string }> = [];
    let closed = false;

    serve(
      routes({
        'POST /api/v1/evals/datasets/ds-1/items/import': async (request: Request) => {
          payloads.push((await request.json()) as { format?: string; content: string });
          return json(
            {
              created_count: 3,
              item_count: 498,
              items: [
                { id: 'i1', dataset_id: 'ds-1', input: 'Q1', variables: {}, expected_output: 'A1', metadata: {} },
                { id: 'i2', dataset_id: 'ds-1', input: 'Q2', variables: {}, expected_output: 'A2', metadata: {} },
                { id: 'i3', dataset_id: 'ds-1', input: 'Q3', variables: {}, expected_output: 'A3', metadata: {} }
              ]
            },
            201
          );
        }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(
      BulkImportDatasetDialog,
      {
        datasetId: 'ds-1',
        datasetName: 'Support Cases',
        itemCount: 498,
        onImported: () => {},
        onClose: () => (closed = true)
      },
      { attach: true }
    );

    const dialog = target.querySelector<HTMLElement>('[data-testid="bulk-import-dataset-dialog"]')!;
    const formatSelect = findControl(dialog, 'Format', HTMLSelectElement);
    formatSelect.value = 'csv';
    formatSelect.dispatchEvent(new Event('change', { bubbles: true }));

    const fileContent = [
      '{"input":"Q1","expected_output":"A1"}',
      '{"input":"Q2","expected_output":"A2"}',
      '{"input":"Q3","expected_output":"A3"}'
    ].join('\n');
    const jsonFile = new File([fileContent], 'cases.json', { type: 'application/json' });
    const fileInput = dialog.querySelector<HTMLInputElement>('#dataset-import-file')!;
    selectFile(fileInput, jsonFile);

    await eventually(() => expect(dialog.querySelector('[data-testid="bulk-import-file-summary"]')).not.toBeNull());

    // Selecting a .json file auto-selects JSONL and hides the raw TextareaField.
    expect(formatSelect.value).toBe('jsonl');
    expect(dialog.querySelector('textarea')).toBeNull();

    const summary = dialog.querySelector<HTMLElement>('[data-testid="bulk-import-file-summary"]')!;
    expect(summary.textContent).toContain('cases.json');
    expect(summary.textContent).toContain('~3 test cases');
    expect(summary.textContent).toContain('Remaining capacity: 2 of 500 items');

    // Estimated 3 rows exceed remaining capacity of 2 -> warning callout shown.
    expect(dialog.textContent).toContain('Estimated 3 test cases exceed the remaining capacity of 2');

    // Clear file resets buffer and restores paste mode.
    clickButton(summary, 'Clear file');
    await eventually(() => expect(dialog.querySelector('[data-testid="bulk-import-file-summary"]')).toBeNull());
    const textarea = dialog.querySelector<HTMLTextAreaElement>('textarea')!;
    expect(textarea).not.toBeNull();
    expect(textarea.value).toBe('');
    expect(findButton(dialog, 'Import items')?.disabled).toBe(true);

    // Re-attach a file and submit from the detached buffer.
    selectFile(fileInput, jsonFile);
    await eventually(() => expect(findButton(dialog, 'Import items')?.disabled).toBe(false));
    clickButton(dialog, 'Import items');

    await eventually(() => {
      expect(payloads).toHaveLength(1);
      expect(closed).toBe(true);
    });
    expect(payloads[0]).toEqual({ format: 'jsonl', content: fileContent });
  });

  it('estimates CSV rows excluding the header row and rejects files over 16 MiB', async () => {
    serve(routes({}), ['read', 'configure']);

    const { target } = mountWithState(
      BulkImportDatasetDialog,
      { datasetId: 'ds-1', datasetName: 'Support Cases', itemCount: 100, onImported: () => {}, onClose: () => {} },
      { attach: true }
    );

    const dialog = target.querySelector<HTMLElement>('[data-testid="bulk-import-dataset-dialog"]')!;
    const fileInput = dialog.querySelector<HTMLInputElement>('#dataset-import-file')!;

    const csvText = 'input,expected_output\n"Hello\nworld","Hi"\n"Bye","Goodbye"\n';
    const csvFile = new File([csvText], 'cases.csv', { type: 'text/csv' });
    selectFile(fileInput, csvFile);

    await eventually(() => expect(dialog.querySelector('[data-testid="bulk-import-file-summary"]')).not.toBeNull());
    expect(findControl(dialog, 'Format', HTMLSelectElement).value).toBe('csv');
    expect(dialog.querySelector('[data-testid="bulk-import-file-summary"]')?.textContent).toContain('~2 test cases');

    // Oversized file is rejected before reading.
    const oversized = new File(['x'], 'huge.jsonl', { type: 'application/x-ndjson' });
    Object.defineProperty(oversized, 'size', { value: 16 * 1024 * 1024 + 1 });
    selectFile(fileInput, oversized);
    await eventually(() => expect(dialog.textContent).toContain('Choose a file smaller than 16 MiB.'));
    expect(dialog.querySelector('[data-testid="bulk-import-file-summary"]')).toBeNull();
  });

  it('marks the form dirty when a detached file is attached so closing prompts before discarding', async () => {
    serve(routes({}), ['read', 'configure']);
    let closed = false;

    const { target } = mountWithState(
      BulkImportDatasetDialog,
      {
        datasetId: 'ds-1',
        datasetName: 'Support Cases',
        itemCount: 10,
        onImported: () => {},
        onClose: () => (closed = true)
      },
      { attach: true }
    );

    const dialog = target.querySelector<HTMLElement>('[data-testid="bulk-import-dataset-dialog"]')!;
    const fileInput = dialog.querySelector<HTMLInputElement>('#dataset-import-file')!;
    selectFile(fileInput, new File(['{"input":"Hello","expected_output":"Hi"}\n'], 'cases.jsonl'));
    await eventually(() => expect(dialog.querySelector('[data-testid="bulk-import-file-summary"]')).not.toBeNull());

    clickButton(dialog, 'Cancel');
    await eventually(() => expect(findButton(target, 'Discard changes')).toBeTruthy());
    expect(closed).toBe(false);

    clickButton(target, 'Discard changes');
    await eventually(() => expect(closed).toBe(true));
  });

  it('links oversized file and payload errors to their controls, renders required legend, and clears errors on edit', async () => {
    const { target } = mountWithState(
      BulkImportDatasetDialog,
      { datasetId: 'ds-1', datasetName: 'Support Evals', onImported: vi.fn(), onClose: vi.fn() },
      { attach: true }
    );

    expect(target.textContent).toContain('Fields marked with * are required.');
    expect(target.querySelector('form')?.hasAttribute('novalidate')).toBe(true);

    const fileInput = findControl(target, 'Upload JSONL, JSON, or CSV file', HTMLInputElement);
    expect(fileInput.id).toBe('dataset-import-file');
    expect(findControl(target, 'Payload content', HTMLTextAreaElement).required).toBe(true);

    const oversizedFile = new File(['x'], 'too-large.jsonl', { type: 'application/x-ndjson' });
    Object.defineProperty(oversizedFile, 'size', { value: 16 * 1024 * 1024 + 1 });
    selectFile(fileInput, oversizedFile);
    flushSync();

    expect(reportedError(fileInput)).toBe('Choose a file smaller than 16 MiB.');
    expect(target.querySelector('.callout')).toBeNull();

    const smallFile = new File(['{"input":"Hello"}'], 'small.jsonl', { type: 'application/x-ndjson' });
    selectFile(fileInput, smallFile);

    await eventually(() => expect(target.querySelector('[data-testid="bulk-import-file-summary"]')).not.toBeNull());
    expect(reportedError(fileInput)).toBeUndefined();
    expect(fileInput.getAttribute('aria-invalid')).toBeNull();

    clickButton(target, 'Clear file');
    await eventually(() => expect(target.querySelector('textarea')).not.toBeNull());
    const payloadInput = findControl(target, 'Payload content', HTMLTextAreaElement);

    const oversizedPayload = 'a'.repeat(16 * 1024 * 1024 + 16);
    setFieldValue(payloadInput, oversizedPayload);
    clickButton(target, 'Import items');

    await eventually(() =>
      expect(reportedError(payloadInput)).toBe('The encoded upload exceeds 16 MiB. Split it into smaller files.')
    );
    expect(target.querySelector('.callout')).toBeNull();
    expect(document.activeElement).toBe(payloadInput);

    setFieldValue(payloadInput, '{"input":"Smaller"}');
    expect(reportedError(payloadInput)).toBeUndefined();
    expect(payloadInput.getAttribute('aria-invalid')).toBeNull();
  });

  it('keeps Callout for API import failures', async () => {
    serve(
      routes({
        'POST /api/v1/evals/datasets/ds-1/items/import': () => json({ detail: 'Import rejected by server' }, 422)
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(
      BulkImportDatasetDialog,
      { datasetId: 'ds-1', datasetName: 'Support Evals', onImported: vi.fn(), onClose: vi.fn() },
      { attach: true }
    );

    const payloadInput = findControl(target, 'Payload content', HTMLTextAreaElement);
    setFieldValue(payloadInput, '{"input":"Hello"}');
    clickButton(target, 'Import items');

    await eventually(() =>
      expect(target.querySelector('.callout')?.textContent).toContain('Import rejected by server')
    );
    expect(reportedError(payloadInput)).toBeUndefined();
  });
});
