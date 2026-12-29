import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import * as downloadModule from '#lib/download.js';
import { exportAuditCsv, exportAuditJsonl } from '#lib/features/access/audit/api.js';
import { exportRequestsCsv, exportRequestsJsonl } from '#lib/features/usage/history/api.js';
import { exportUsageCsv } from '#lib/features/usage/usage.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { serve } from '#lib/session/test/transport.js';
import { mountState } from '#test/mount.js';
import { useExportController } from './exportController.svelte';

function createAbortError(message = 'The operation was aborted.') {
  const error = new Error(message);
  error.name = 'AbortError';
  return error;
}

describe('useExportController', () => {
  it('aborts in-flight exports on unmount, suppresses AbortError, and never calls downloadBlob', async () => {
    const downloadSpy = vi.spyOn(downloadModule, 'downloadBlob').mockImplementation(() => {});
    const { value: controller, unmount } = mountState(() =>
      useExportController({
        csv: { label: 'CSV', fallback: 'CSV failed' },
        jsonl: { label: 'JSONL', fallback: 'JSONL failed' }
      })
    );

    let csvSignal!: AbortSignal;
    let jsonlSignal!: AbortSignal;
    const csvPending = Promise.withResolvers<string>();
    const jsonlPending = Promise.withResolvers<string>();

    const csvRun = controller.run('csv', {
      fetch: (signal) => {
        csvSignal = signal;
        return new Promise<string>((resolve, reject) => {
          signal.addEventListener('abort', () => reject(createAbortError()), { once: true });
          void csvPending.promise.then(resolve, reject);
        });
      },
      filename: 'audit.csv',
      type: 'text/csv'
    });

    // Simulate a fetch that ignores AbortSignal and resolves after unmount.
    const jsonlRun = controller.run('jsonl', {
      fetch: (signal) => {
        jsonlSignal = signal;
        return jsonlPending.promise;
      },
      filename: 'audit.jsonl',
      type: 'application/x-ndjson'
    });

    expect(controller.busy('csv')).toBe(true);
    expect(controller.busy('jsonl')).toBe(true);
    expect(csvSignal.aborted).toBe(false);
    expect(jsonlSignal.aborted).toBe(false);

    await unmount();

    expect(csvSignal.aborted).toBe(true);
    expect(jsonlSignal.aborted).toBe(true);
    expect(controller.busy('csv')).toBe(false);
    expect(controller.busy('jsonl')).toBe(false);

    jsonlPending.resolve('{"id":"evt-1"}\n');
    expect(await csvRun).toBe(false);
    expect(await jsonlRun).toBe(false);
    expect(controller.hasErrors).toBe(false);
    expect(controller.errors).toEqual([]);
    expect(downloadSpy).not.toHaveBeenCalled();
  });

  it('aborts in-flight exports on principal change, suppresses AbortError, and blocks downloadBlob', async () => {
    const downloadSpy = vi.spyOn(downloadModule, 'downloadBlob').mockImplementation(() => {});
    authLifecycle.establishSession({
      user: {
        id: 'user-a',
        email: 'a@example.test',
        display_name: 'User A',
        role: 'owner',
        access_scope: 'global',
        operations: []
      },
      csrf_token: 'csrf-a'
    });

    const { value: controller } = mountState(() =>
      useExportController({ csv: { label: 'CSV', fallback: 'CSV failed' } })
    );

    let capturedSignal!: AbortSignal;
    const pending = Promise.withResolvers<string>();
    const run = controller.run('csv', {
      fetch: (signal) => {
        capturedSignal = signal;
        return pending.promise;
      },
      filename: 'usage.csv',
      type: 'text/csv'
    });

    expect(controller.busy('csv')).toBe(true);

    authLifecycle.establishSession({
      user: {
        id: 'user-b',
        email: 'b@example.test',
        display_name: 'User B',
        role: 'owner',
        access_scope: 'global',
        operations: []
      },
      csrf_token: 'csrf-b'
    });
    flushSync();

    expect(capturedSignal.aborted).toBe(true);
    expect(controller.busy('csv')).toBe(false);

    pending.resolve('col\n1\n');
    expect(await run).toBe(false);
    expect(controller.hasErrors).toBe(false);
    expect(downloadSpy).not.toHaveBeenCalled();
  });

  it('isolates concurrent slot busy state and errors without clobbering across formats', async () => {
    const downloadSpy = vi.spyOn(downloadModule, 'downloadBlob').mockImplementation(() => {});
    const { value: controller } = mountState(() =>
      useExportController({
        csv: { label: 'CSV', fallback: 'CSV failed' },
        jsonl: { label: 'JSONL', fallback: 'JSONL failed' }
      })
    );

    const csvPending = Promise.withResolvers<string>();
    const jsonlPending = Promise.withResolvers<string>();

    const csvRun = controller.run('csv', {
      fetch: () => csvPending.promise,
      filename: 'olp-requests.csv',
      type: 'text/csv'
    });
    // Duplicate trigger on a busy slot is ignored.
    const duplicateCsv = await controller.run('csv', {
      fetch: () => Promise.resolve('duplicate'),
      filename: 'olp-requests.csv',
      type: 'text/csv'
    });
    expect(duplicateCsv).toBe(false);

    const jsonlRun = controller.run('jsonl', {
      fetch: () => jsonlPending.promise,
      filename: 'olp-requests.jsonl',
      type: 'application/x-ndjson'
    });

    expect(controller.busy('csv')).toBe(true);
    expect(controller.busy('jsonl')).toBe(true);

    csvPending.reject(new Error('CSV backend timeout'));
    expect(await csvRun).toBe(false);
    expect(controller.busy('csv')).toBe(false);
    expect(controller.busy('jsonl')).toBe(true);
    expect(controller.error('csv')).toBe('CSV backend timeout');
    expect(controller.error('jsonl')).toBe('');

    // JSONL succeeding must not wipe out the CSV error.
    jsonlPending.resolve('{"id":"req-1"}\n');
    expect(await jsonlRun).toBe(true);
    expect(controller.busy('jsonl')).toBe(false);
    expect(controller.error('csv')).toBe('CSV backend timeout');
    expect(controller.errors).toEqual([{ slot: 'csv', label: 'CSV', message: 'CSV backend timeout' }]);
    expect(downloadSpy).toHaveBeenCalledTimes(1);
    expect(downloadSpy).toHaveBeenCalledWith(expect.any(Blob), 'olp-requests.jsonl');

    // Starting and failing JSONL keeps both errors in slot order.
    const jsonlFail = await controller.run('jsonl', {
      fetch: () => Promise.reject(new Error('JSONL serialization failed')),
      filename: 'olp-requests.jsonl',
      type: 'application/x-ndjson'
    });
    expect(jsonlFail).toBe(false);
    expect(controller.errors).toEqual([
      { slot: 'csv', label: 'CSV', message: 'CSV backend timeout' },
      { slot: 'jsonl', label: 'JSONL', message: 'JSONL serialization failed' }
    ]);

    // Retrying CSV clears only CSV's error while keeping JSONL's error intact.
    const csvRetry = await controller.run('csv', {
      fetch: () => Promise.resolve('id\nreq-1\n'),
      filename: 'olp-requests.csv',
      type: 'text/csv'
    });
    expect(csvRetry).toBe(true);
    expect(controller.error('csv')).toBe('');
    expect(controller.error('jsonl')).toBe('JSONL serialization failed');
    expect(controller.errors).toEqual([{ slot: 'jsonl', label: 'JSONL', message: 'JSONL serialization failed' }]);
    expect(downloadSpy).toHaveBeenCalledTimes(2);
    expect(downloadSpy).toHaveBeenLastCalledWith(expect.any(Blob), 'olp-requests.csv');
  });

  it('suppresses AbortError rejections and clears active work and errors on reset', async () => {
    const downloadSpy = vi.spyOn(downloadModule, 'downloadBlob').mockImplementation(() => {});
    const { value: controller } = mountState(() =>
      useExportController({
        csv: { label: 'CSV', fallback: 'CSV failed' },
        jsonl: { label: 'JSONL', fallback: 'JSONL failed' }
      })
    );

    // External AbortError is suppressed.
    const externalAbort = await controller.run('csv', {
      fetch: () => Promise.reject(createAbortError('Request cancelled')),
      filename: 'olp-audit.csv',
      type: 'text/csv'
    });
    expect(externalAbort).toBe(false);
    expect(controller.hasErrors).toBe(false);

    // Set an error on CSV, start an in-flight JSONL export, then call reset().
    await controller.run('csv', {
      fetch: () => Promise.reject(new Error('Gateway unavailable')),
      filename: 'olp-audit.csv',
      type: 'text/csv'
    });
    expect(controller.error('csv')).toBe('Gateway unavailable');

    let jsonlSignal!: AbortSignal;
    const jsonlRun = controller.run('jsonl', {
      fetch: (signal) => {
        jsonlSignal = signal;
        return new Promise<string>((_resolve, reject) => {
          signal.addEventListener('abort', () => reject(createAbortError()), { once: true });
        });
      },
      filename: 'olp-audit.jsonl',
      type: 'application/x-ndjson'
    });

    controller.reset();

    expect(jsonlSignal.aborted).toBe(true);
    expect(controller.busy('jsonl')).toBe(false);
    expect(controller.hasErrors).toBe(false);
    expect(controller.errors).toEqual([]);
    expect(await jsonlRun).toBe(false);
    expect(downloadSpy).not.toHaveBeenCalled();
  });
});

describe('export API AbortSignal forwarding', () => {
  it.each([
    {
      name: 'exportAuditCsv',
      path: '/api/v1/audit/export.csv',
      invoke: (signal: AbortSignal) => exportAuditCsv({ outcome: 'success' }, signal)
    },
    {
      name: 'exportAuditJsonl',
      path: '/api/v1/audit/export.jsonl',
      invoke: (signal: AbortSignal) => exportAuditJsonl({ outcome: 'success' }, signal)
    },
    {
      name: 'exportRequestsCsv',
      path: '/api/v1/requests/export.csv',
      invoke: (signal: AbortSignal) => exportRequestsCsv({ route: 'support-chat' }, signal)
    },
    {
      name: 'exportRequestsJsonl',
      path: '/api/v1/requests/export.jsonl',
      invoke: (signal: AbortSignal) => exportRequestsJsonl({ route: 'support-chat' }, 'eval_record', signal)
    },
    {
      name: 'exportUsageCsv',
      path: '/api/v1/usage/export.csv',
      invoke: (signal: AbortSignal) =>
        exportUsageCsv({ start: '2026-01-01T00:00:00Z', end: '2026-01-02T00:00:00Z' }, 'route', signal)
    }
  ])('forwards AbortSignal in $name and cancels the underlying fetch request', async ({ path, invoke }) => {
    let seenPath = '';
    let seenAborted = false;
    serve((request) => {
      seenPath = new URL(request.url).pathname;
      seenAborted = request.signal.aborted;
      if (request.signal.aborted) {
        return Promise.reject(createAbortError());
      }
      return new Promise<Response>((_resolve, reject) => {
        request.signal.addEventListener('abort', () => reject(createAbortError()), { once: true });
      });
    });

    const alreadyAborted = new AbortController();
    alreadyAborted.abort();
    await expect(invoke(alreadyAborted.signal)).rejects.toMatchObject({ name: 'AbortError' });
    expect(seenPath).toBe(path);
    expect(seenAborted).toBe(true);
  });
});
