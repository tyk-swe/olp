import { afterEach, expect, it, vi } from 'vitest';
import type { beforeNavigate } from '$app/navigation';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];
const navGuards = vi.hoisted(() => [] as ((event: BeforeNavigate) => void)[]);
vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => navGuards.push(guard),
  goto: vi.fn(() => Promise.resolve())
}));

const { default: PricingSourcesPanel } = await import('./PricingSourcesPanel.svelte');

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  navGuards.length = 0;
});

function attemptNavigation(to: string) {
  const cancel = vi.fn();
  const event = {
    type: 'link',
    shallow: false,
    from: { url: new URL('/pricing', 'http://console.test') },
    to: { url: new URL(to, 'http://console.test') },
    cancel
  } as unknown as BeforeNavigate;
  navGuards.forEach((guard) => guard(event));
  return cancel;
}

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
  toggle.click();
  await eventually(() => expect(toggle.getAttribute('aria-checked')).toBe('false'));

  const saveButton = findButton(target, 'Save schedule')!;
  saveButton.click();
  await eventually(() =>
    expect(patched).toHaveBeenCalledExactlyOnceWith({ sync_interval_seconds: 43200, auto_publish: false })
  );
});

it('asks before replacing an active dirty edit target with another pricing source', async () => {
  const secondSource = { ...source, id: 'source-2', name: 'Secondary price list', etag: 'etag-2' };
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      return json({ items: [source, secondSource], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Secondary price list'));

  const editButtons = () =>
    Array.from(target.querySelectorAll('button')).filter((btn) => btn.textContent?.trim() === 'Edit');
  editButtons()[0]!.click();
  const nameInput = await eventually(() => findControl(target, 'Name'));
  expect(nameInput.value).toBe('Example price list');
  setFieldValue(nameInput, 'Modified price list');

  // Clicking Edit on the second source triggers discard confirmation
  editButtons()[0]!.click();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');

  // Cancelling preserves the current edit target and draft
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(findControl(target, 'Name').value).toBe('Modified price list');

  // Confirming switches to the second source
  editButtons()[0]!.click();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(true);
  await eventually(() => expect(findControl(target, 'Name').value).toBe('Secondary price list'));
});

it('guards navigation when schedule drafts or create inputs have unsaved changes', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      return json({ items: [source], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Example price list'));

  // Clean initially
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Editing schedule draft triggers guardUnsavedChanges
  const scheduleSelect = findControl(target, 'Sync schedule', HTMLSelectElement);
  setFieldValue(scheduleSelect, '43200');
  const cancel = attemptNavigation('/providers');
  expect(cancel).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);

  // Reverting schedule draft back to saved value clears dirty state
  setFieldValue(scheduleSelect, '');
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();
});
