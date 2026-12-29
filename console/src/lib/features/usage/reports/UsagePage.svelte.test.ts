import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState } from '#test/mount.js';
import UsagePage from './UsagePage.svelte';

const mockPage = vi.hoisted(() => ({
  url: new URL(
    'http://console.test/usage?start=2026-01-01T00%3A00%3A00.000Z&end=2026-01-02T00%3A00%3A00.000Z&dimension=route&granularity=hour'
  )
}));

vi.mock('$app/navigation', () => ({
  goto: vi.fn((url: string) => {
    mockPage.url = new URL(url, 'http://console.test');
    return Promise.resolve();
  })
}));
vi.mock('$app/state', () => ({ page: mockPage }));

const usageSummary = {
  request_count: 1,
  error_count: 0,
  input_tokens: 100,
  output_tokens: 50,
  cached_input_tokens: 0,
  cache_write_input_tokens: 0,
  estimated_cost: '0.0010',
  currency: 'USD',
  unpriced_count: 0,
  incomplete_count: 0,
  complete: true,
  request_metadata_gap_events: 0,
  uncertain_request_metadata_gap_count: 0,
  request_metadata_consumer: { state: 'healthy' },
  coverage: { approximate: false, range_complete: true, excluded_partial_aggregate_boundaries: 0 }
};

describe('UsagePage CSV export lifecycle', () => {
  it('clears stale export errors on filter reset and aborts pending exports on unmount', async () => {
    const createUrl = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:usage-export');
    const revokeUrl = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
    let exportCalls = 0;
    let exportSignal!: AbortSignal;

    try {
      serve(
        routes({
          'GET /api/v1/usage/summary': () => json(usageSummary),
          'GET /api/v1/usage/time-series': () => json({ items: [] }),
          'GET /api/v1/usage/breakdown': () => json({ items: [] }),
          'GET /api/v1/usage/export.csv': (request) => {
            exportCalls += 1;
            exportSignal = request.signal;
            if (exportCalls === 1) {
              return json({ title: 'Usage CSV unavailable', status: 500 }, 500);
            }
            return new Promise<Response>((_resolve, reject) => {
              request.signal.addEventListener(
                'abort',
                () => {
                  const err = new Error('aborted');
                  err.name = 'AbortError';
                  reject(err);
                },
                { once: true }
              );
            });
          }
        }),
        ['usage']
      );

      const { target, unmount } = mountWithState(UsagePage, {}, { attach: true });

      await eventually(() => {
        expect(target.textContent).toContain('Download CSV');
      });

      // Trigger failing CSV export.
      clickButton(target, 'Download CSV');
      await eventually(() => {
        expect(target.textContent).toContain('CSV export failed');
        expect(target.textContent).toContain('Usage CSV unavailable');
      });

      // Resetting filters clears the stale export error banner.
      clickButton(target, 'Reset');
      flushSync();
      await eventually(() => {
        expect(target.textContent).not.toContain('Usage CSV unavailable');
      });

      // Starting another export and unmounting aborts the request and never calls downloadBlob.
      clickButton(target, 'Download CSV');
      await eventually(() => {
        expect(exportCalls).toBe(2);
        expect(exportSignal.aborted).toBe(false);
      });

      await unmount();
      expect(exportSignal.aborted).toBe(true);
      expect(createUrl).not.toHaveBeenCalled();
    } finally {
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });
});
