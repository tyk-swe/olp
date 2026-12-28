import { afterEach, expect, it, vi } from 'vitest';
import type { beforeNavigate } from '$app/navigation';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, serve } from '#lib/session/test/transport.js';
import { visibleLabel } from '#test/a11y.js';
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
const listedSnapshot = {
  id: 'snapshot-1',
  source_id: 'source-1',
  sha256: 'a'.repeat(64),
  price_count: 1,
  currency: 'USD',
  fetched_at: '2026-01-01T00:00:00Z',
  catalog: null
};
const snapshot = { ...listedSnapshot, document: {} };

it('reports a refused publication at the input that holds it', async () => {
  const reply = Promise.withResolvers<void>();
  const published = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      if (request.url.includes('/snapshots?')) return json({ items: [listedSnapshot], next_cursor: null });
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

it('gates schedule saving on dirty state, supports reset, and saves sync schedule changes', async () => {
  const patched = vi.fn();
  let currentSource = {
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
  const revisionQueries: string[] = [];
  serve(
    async (request) => {
      const url = new URL(request.url);
      const path = url.pathname;
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-06-01T00:00:00Z' });
      if (path === '/api/v1/pricing/revisions') {
        revisionQueries.push(url.search);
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
              price_count: 751,
              currency: 'USD'
            }
          ],
          next_cursor: null
        });
      }
      if (request.method === 'PATCH' && path === '/api/v1/pricing/sources/source-catalog') {
        const body = await request.json();
        patched(body);
        currentSource = {
          ...currentSource,
          etag: 'etag-catalog-2',
          sync_interval_seconds: body.sync_interval_seconds,
          auto_publish: body.auto_publish
        };
        return json(currentSource);
      }
      return json({ items: [currentSource], next_cursor: null });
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
  expect(revisionQueries).toContain('?limit=1');
  expect(revisionQueries.every((q) => !q.includes('include_prices=true'))).toBe(true);

  // Clean state: shows Up to date, no Save schedule / Reset / Unsaved changes, and no inline create form.
  expect(target.textContent).toContain('Up to date');
  expect(findButton(target, 'Save schedule')).toBeUndefined();
  expect(findButton(target, 'Reset')).toBeUndefined();
  expect(target.textContent).not.toContain('Unsaved changes');
  expect(target.querySelector('form')).toBeNull();

  // Edit schedule interval -> dirty state appears; clicking Reset restores saved values.
  const scheduleSelect = findControl(target, 'Sync schedule', HTMLSelectElement);
  expect(scheduleSelect.value).toBe('86400');
  setFieldValue(scheduleSelect, '43200');
  await eventually(() => expect(target.textContent).toContain('Unsaved changes'));
  expect(findButton(target, 'Save schedule')).toBeDefined();
  const resetButton = findButton(target, 'Reset');
  expect(resetButton).toBeDefined();

  resetButton!.click();
  await eventually(() => expect(scheduleSelect.value).toBe('86400'));
  expect(findButton(target, 'Save schedule')).toBeUndefined();
  expect(target.textContent).toContain('Up to date');

  // Change schedule to Every 12 hours and toggle auto-publish off, then save.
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
  await eventually(() => expect(findButton(target, 'Save schedule')).toBeUndefined());
  expect(target.textContent).toContain('Up to date');
});

it('loads background-synced snapshots on disclosure expand without calling refresh and handles empty and error states', async () => {
  const refreshed = vi.fn();
  const listed = vi.fn();
  let snapshotMode: 'error' | 'empty' | 'list' = 'error';

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      if (path.endsWith('/refresh')) {
        refreshed();
        return json({ source, snapshot, diff: { added_count: 0, changed_count: 0, removed_count: 0 }, skipped: [] });
      }
      if (path.endsWith('/snapshots')) {
        listed();
        if (snapshotMode === 'error') {
          return json({ title: 'Server error', status: 500, detail: 'Database temporarily unavailable' }, 500);
        }
        if (snapshotMode === 'empty') {
          return json({ items: [], next_cursor: null });
        }
        return json({ items: [listedSnapshot], next_cursor: null });
      }
      return json({ items: [source], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Example price list'));

  // Snapshots are collapsed initially and neither snapshots nor refresh have been called.
  const toggle = findButton(target, 'Snapshots')!;
  expect(toggle).toBeDefined();
  expect(toggle.getAttribute('aria-expanded')).toBe('false');
  expect(listed).not.toHaveBeenCalled();
  expect(refreshed).not.toHaveBeenCalled();

  // Expanding triggers listPricingSourceSnapshots and renders retryable error state on failure.
  toggle.click();
  await eventually(() => expect(target.textContent).toContain('Could not load snapshots.'));
  expect(listed).toHaveBeenCalledTimes(1);
  expect(refreshed).not.toHaveBeenCalled();

  // Retrying after switching to empty state shows clear empty message.
  snapshotMode = 'empty';
  findButton(target, 'Try again')!.click();
  await eventually(() => expect(target.textContent).toContain('No snapshots fetched yet.'));
  expect(findButton(target, 'Snapshots (0)')).toBeDefined();

  // Collapsing and re-expanding after switching to list state shows background-synced snapshot.
  snapshotMode = 'list';
  findButton(target, 'Snapshots (0)')!.click();
  await eventually(() => expect(toggle.getAttribute('aria-expanded')).toBe('false'));
  findButton(target, 'Snapshots (0)')!.click();
  await eventually(() => expect(target.textContent).toContain('aaaaaaaaaaaaaaaa…'));
  expect(findButton(target, 'Snapshots (1)')).toBeDefined();
  expect(findButton(target, 'Publish…')).toBeDefined();
  expect(refreshed).not.toHaveBeenCalled();
});

it('opens Add pricing source in a centered dialog with unsaved-change protection and submits new sources', async () => {
  const created = vi.fn();
  const sources = [source];

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      if (request.method === 'POST' && path === '/api/v1/pricing/sources') {
        const body = await request.json();
        created(body);
        const added = {
          ...source,
          id: 'source-2',
          name: body.name,
          format: body.format,
          url: body.url,
          etag: 'etag-2'
        };
        sources.push(added);
        return json(added, 201);
      }
      return json({ items: sources, next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Example price list'));

  // Create form is not shown until Add pricing source is clicked.
  expect(target.querySelector('dialog')).toBeNull();
  findButton(target, 'Add pricing source')!.click();

  await eventually(() => expect(target.querySelector('dialog.center')).not.toBeNull());
  const addDialog = target.querySelector<HTMLDialogElement>('dialog.center')!;
  const formatSelect = findControl(target, 'Format', HTMLSelectElement);
  expect(formatSelect.value).toBe('catalog');

  // Clicking the backdrop when clean does not dismiss the modal.
  addDialog.click();
  expect(addDialog.open).toBe(true);
  expect(target.querySelectorAll('dialog')).toHaveLength(1);

  // Typing unsaved input and clicking the backdrop keeps the modal open without prompting.
  const nameInput = findControl(target, 'Source name');
  setFieldValue(nameInput, 'Draft mirror');
  addDialog.click();
  expect(addDialog.open).toBe(true);
  expect(target.querySelectorAll('dialog')).toHaveLength(1);
  expect(target.textContent).not.toContain('Discard unsaved changes?');

  // Clicking Cancel triggers discard confirmation.
  findButton(target, 'Cancel')!.click();
  await eventually(() => expect(target.textContent).toContain('Discard unsaved changes?'));

  // Confirming discard closes the dialog and resets inputs.
  findButton(target, 'Discard changes')!.click();
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());

  // Reopen, fill in a new price list source, and submit.
  findButton(target, 'Add pricing source')!.click();
  await eventually(() => expect(target.querySelector('dialog.center')).not.toBeNull());
  expect(findControl(target, 'Source name').value).toBe('');

  setFieldValue(findControl(target, 'Source name'), 'Production mirror');
  setFieldValue(findControl(target, 'Format', HTMLSelectElement), 'prices');
  setFieldValue(findControl(target, 'Document URL'), 'https://prices.example.test/prod.json');

  findButton(target, 'Create pricing source')!.click();
  await eventually(() =>
    expect(created).toHaveBeenCalledExactlyOnceWith({
      name: 'Production mirror',
      format: 'prices',
      url: 'https://prices.example.test/prod.json'
    })
  );
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  await eventually(() => expect(target.textContent).toContain('Production mirror'));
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

  const editButtons = () => Array.from(target.querySelectorAll('button')).filter((btn) => visibleLabel(btn) === 'Edit');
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

it('restores focus across edit form, sync schedule, and snapshot publish transitions', async () => {
  let currentSource: Omit<typeof source, 'sync_interval_seconds'> & { sync_interval_seconds: number | null } = {
    ...source
  };
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/pricing/revisions') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/reference-catalog')
        return json({ model_count: 184, vendor_count: 11, published_at: '2026-01-01T00:00:00Z' });
      if (request.url.includes('/snapshots?')) return json({ items: [snapshot], next_cursor: null });
      if (request.url.endsWith('/refresh'))
        return json({
          source: currentSource,
          snapshot,
          diff: { added_count: 0, changed_count: 0, removed_count: 0 },
          skipped: []
        });
      if (request.url.endsWith('/publish')) {
        return json({ revision: 2, source_snapshot_id: snapshot.id }, 201);
      }
      if (request.method === 'PATCH') {
        const patch = (await request.json()) as Record<string, unknown>;
        currentSource = {
          ...currentSource,
          ...(typeof patch.name === 'string' ? { name: patch.name } : {}),
          ...('sync_interval_seconds' in patch
            ? { sync_interval_seconds: patch.sync_interval_seconds as number | null }
            : {}),
          etag: `${currentSource.etag}-next`
        };
        return json(currentSource);
      }
      return json({ items: [currentSource], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Example price list'));

  const editButton = () => target.querySelector<HTMLButtonElement>('[data-edit-source]')!;
  const scheduleSelect = () => target.querySelector<HTMLSelectElement>(`#sync-schedule-${source.id}`)!;

  // 1. Opening edit form focuses Name input; cancelling restores Edit button
  editButton().focus();
  editButton().click();
  await eventually(() => expect(document.activeElement).toBe(findControl(target, 'Name')));

  const cancelEditBtn = findButton(target, 'Cancel')!;
  cancelEditBtn.focus();
  cancelEditBtn.click();
  await eventually(() => expect(document.activeElement).toBe(editButton()));

  // 2. Saving edit form restores Edit button
  editButton().focus();
  editButton().click();
  await eventually(() => expect(document.activeElement).toBe(findControl(target, 'Name')));
  setFieldValue(findControl(target, 'Name'), 'Renamed price list');
  const saveEditBtn = findButton(target, 'Save')!;
  saveEditBtn.focus();
  saveEditBtn.click();
  await eventually(() => expect(document.activeElement).toBe(editButton()));

  // 3. Resetting sync schedule restores #sync-schedule-${source.id}
  setFieldValue(scheduleSelect(), '43200');
  const resetBtn = await eventually(() => {
    const btn = findButton(target, 'Reset');
    expect(btn).toBeDefined();
    return btn!;
  });
  resetBtn.focus();
  resetBtn.click();
  await eventually(() => expect(document.activeElement).toBe(scheduleSelect()));

  // 4. Saving sync schedule restores #sync-schedule-${source.id}
  setFieldValue(scheduleSelect(), '86400');
  const saveScheduleBtn = await eventually(() => {
    const btn = findButton(target, 'Save schedule');
    expect(btn).toBeDefined();
    return btn!;
  });
  saveScheduleBtn.focus();
  saveScheduleBtn.click();
  await eventually(() => expect(document.activeElement).toBe(scheduleSelect()));

  // 5. Completing snapshot publication restores Publish… button
  findButton(target, 'Refresh')!.click();
  const publishTrigger = await eventually(() => {
    const btn = findButton(target, 'Publish…');
    expect(btn).toBeDefined();
    return btn!;
  });
  publishTrigger.focus();
  publishTrigger.click();
  await eventually(() => expect(document.activeElement).toBe(findControl(target, 'Effective at')));

  const submitPublishBtn = findButton(target, 'Publish')!;
  submitPublishBtn.focus();
  submitPublishBtn.click();
  await eventually(() => {
    const restoredTrigger = findButton(target, 'Publish…');
    expect(restoredTrigger).toBeDefined();
    expect(document.activeElement).toBe(restoredTrigger);
  });
});
