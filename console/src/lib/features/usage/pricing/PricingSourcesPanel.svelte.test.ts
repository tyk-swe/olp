import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import PricingSourcesPanel from './PricingSourcesPanel.svelte';

const source = {
  id: 'source-1',
  name: 'Example price list',
  format: 'prices',
  url: 'https://prices.example.test/list.json',
  enabled: true,
  etag: 'etag-1',
  created_by: 'user-1',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  sync_interval_seconds: null,
  auto_publish: false,
  last_sync_at: null,
  last_sync_status: null,
  last_sync_error: null,
  next_sync_at: null
};
const snapshot = {
  id: 'snapshot-1',
  sha256: 'a'.repeat(64),
  price_count: 1,
  currency: 'USD',
  fetched_at: '2026-01-01T00:00:00Z',
  document: {}
};

it('reports a refused publication at the input that holds it', async () => {
  const reply = Promise.withResolvers<void>();
  const published = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      if (request.url.includes('/snapshots?')) return json({ items: [snapshot], next_cursor: null });
      if (request.url.endsWith('/refresh'))
        return json({ source, snapshot, diff: { added_count: 0, changed_count: 0, removed_count: 0 }, skipped: [] });
      if (request.url.endsWith('/publish')) {
        published(await request.json());
        await reply.promise;
        return json(
          {
            title: 'Invalid request',
            status: 422,
            errors: { effective_at: [{ code: 'invalid', message: 'Choose an effective time now or in the future.' }] }
          },
          422
        );
      }
      return json({ items: [source], next_cursor: null });
    },
    ['usage', 'settings']
  );
  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  const button = (label: string) =>
    eventually(() => {
      const found = findButton(target, label);
      expect(found).toBeDefined();
      return found!;
    });
  const input = (label: string) => findControl(target, label);
  const overridesField = () => findControl(target, 'Overrides JSON', HTMLTextAreaElement);

  (await button('Refresh')).click();
  (await button('Publish…')).click();
  const publish = await button('Publish');
  setFieldValue(overridesField(), '{"model":"example"}');
  publish.click();

  await eventually(() => expect(document.activeElement).toBe(overridesField()));
  expect(reportedError(overridesField())).toBe('Overrides must be a JSON array of price entries.');
  expect(published).not.toHaveBeenCalled();

  setFieldValue(overridesField(), '[]');
  const effective = input('Effective at');
  Object.defineProperty(effective, 'validity', { configurable: true, value: { badInput: true } });
  publish.click();

  await eventually(() => expect(document.activeElement).toBe(effective));
  expect(reportedError(effective)).toBe('Enter a complete date and time, or leave it blank.');
  expect(published).not.toHaveBeenCalled();

  Object.defineProperty(effective, 'validity', { configurable: true, value: { badInput: false } });
  publish.click();

  await eventually(() => expect(published).toHaveBeenCalledOnce());
  expect(effective.matches(':disabled')).toBe(true);
  reply.resolve();
  await eventually(() => expect(reportedError(effective)).toBe('Choose an effective time now or in the future.'));
  expect(effective.matches(':disabled')).toBe(false);
  expect(reportedError(overridesField())).toBeUndefined();
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
  expect(published).toHaveBeenCalledExactlyOnceWith({ effective_at: null, overrides: [] });

  const scheduled = '2099-01-01T12:00';
  setFieldValue(effective, scheduled);
  publish.click();
  await eventually(() =>
    expect(published).toHaveBeenLastCalledWith({ effective_at: new Date(scheduled).toISOString(), overrides: [] })
  );
});

it('defaults source creation format to catalog and saves sync schedule changes', async () => {
  const patched = vi.fn();
  const seededSource = {
    id: 'source-catalog',
    name: 'Bundled reference catalog',
    format: 'catalog',
    url: null,
    enabled: true,
    etag: 'etag-catalog-1',
    created_by: null,
    created_at: '2026-06-01T00:00:00Z',
    updated_at: '2026-06-01T00:00:00Z',
    sync_interval_seconds: 86400,
    auto_publish: true,
    last_sync_at: new Date(Date.now() - 12 * 60_000).toISOString(),
    last_sync_status: 'published',
    last_sync_error: null,
    next_sync_at: new Date(Date.now() + 23 * 3600_000).toISOString()
  };
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-06-01T00:00:00Z' });
      if (path === '/api/v1/pricing/revisions')
        return json({
          items: [
            {
              id: 'rev-1',
              revision: 1,
              effective_at: '2026-06-01T00:00:00Z',
              created_by: null,
              created_at: '2026-06-01T00:00:00Z',
              source_snapshot_id: 'snap-1',
              source_name: 'Bundled reference catalog',
              prices: [{ currency: 'USD', provider_kind: 'openai', model: 'gpt-4o', operation: 'generation' }]
            }
          ],
          next_cursor: null
        });
      if (request.method === 'PATCH' && path === '/api/v1/pricing/sources/source-catalog') {
        const body = await request.json();
        patched(body);
        return json({
          ...seededSource,
          etag: 'etag-catalog-2',
          sync_interval_seconds: body.sync_interval_seconds,
          auto_publish: body.auto_publish
        });
      }
      return json({ items: [seededSource], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Bundled reference catalog'));
  await eventually(() =>
    expect(target.textContent).toContain(
      'Active in Revision 1 · 184 models across 11 vendors · USD · Seeded automatically at startup'
    )
  );

  // Format dropdown in Add pricing source form defaults to catalog.
  const formatSelect = findControl(target, 'Format', HTMLSelectElement);
  expect(formatSelect.value).toBe('catalog');

  // Change schedule to Every 12 hours and toggle auto-publish off, then save.
  const scheduleSelect = findControl(target, 'Sync schedule', HTMLSelectElement);
  expect(scheduleSelect.value).toBe('86400');
  setFieldValue(scheduleSelect, '43200');

  const toggle = target.querySelector('[role="switch"]') as HTMLButtonElement;
  expect(toggle.getAttribute('aria-checked')).toBe('true');
  expect(toggle.getAttribute('aria-describedby')).toBe('auto-publish-note-source-catalog');
  expect(target.querySelector('#auto-publish-note-source-catalog')?.textContent?.trim()).toBe(
    'Publishes automatically when signature and publish date advance'
  );
  toggle.click();
  await eventually(() => expect(toggle.getAttribute('aria-checked')).toBe('false'));

  const saveButton = findButton(target, 'Save schedule')!;
  saveButton.click();
  await eventually(() =>
    expect(patched).toHaveBeenCalledExactlyOnceWith({ sync_interval_seconds: 43200, auto_publish: false })
  );
});

it('links the auto-publish switch to its unsigned-source warning via aria-describedby', async () => {
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      return json({ items: [source], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.querySelector('[role="switch"]')).not.toBeNull());

  const toggle = target.querySelector<HTMLButtonElement>('[role="switch"]')!;
  const noteId = toggle.getAttribute('aria-describedby');
  expect(noteId).toBe('auto-publish-note-source-1');
  const note = target.querySelector(`#${noteId}`);
  expect(note?.tagName).toBe('SMALL');
  expect(note?.textContent?.trim()).toBe('Unsigned external price list — enable only if you trust this URL');
});
