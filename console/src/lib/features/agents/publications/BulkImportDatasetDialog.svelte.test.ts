import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import BulkImportDatasetDialog from './BulkImportDatasetDialog.svelte';

describe('BulkImportDatasetDialog', () => {
  it('links oversized file and payload errors to their controls, renders required legend, and clears errors on edit', async () => {
    const { target } = mountWithState(
      BulkImportDatasetDialog,
      { datasetId: 'ds-1', datasetName: 'Support Evals', onImported: vi.fn(), onClose: vi.fn() },
      { attach: true }
    );

    expect(target.textContent).toContain('Fields marked with * are required.');
    expect(target.querySelector('form')?.hasAttribute('novalidate')).toBe(true);

    const fileInput = findControl(target, 'Upload CSV or JSONL file', HTMLInputElement);
    const payloadInput = findControl(target, 'Payload content', HTMLTextAreaElement);
    expect(fileInput.id).toBe('dataset-import-file');
    expect(payloadInput.required).toBe(true);

    const oversizedFile = new File(['x'], 'too-large.jsonl', { type: 'application/x-ndjson' });
    Object.defineProperty(oversizedFile, 'size', { value: 16 * 1024 * 1024 + 1 });
    Object.defineProperty(fileInput, 'files', { value: [oversizedFile], configurable: true });
    fileInput.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    expect(reportedError(fileInput)).toBe('Choose a file smaller than 16 MiB.');
    expect(target.querySelector('.callout')).toBeNull();

    const smallFile = new File(['{"input":"Hello"}'], 'small.jsonl', { type: 'application/x-ndjson' });
    Object.defineProperty(fileInput, 'files', { value: [smallFile], configurable: true });
    fileInput.dispatchEvent(new Event('change', { bubbles: true }));

    await eventually(() => expect(payloadInput.value).toBe('{"input":"Hello"}'));
    expect(reportedError(fileInput)).toBeUndefined();
    expect(fileInput.getAttribute('aria-invalid')).toBeNull();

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
