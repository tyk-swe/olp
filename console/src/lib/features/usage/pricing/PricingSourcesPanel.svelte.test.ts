import { expect, it, vi } from 'vitest';
import { ifMatch } from '#lib/management/http.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import PricingSourcesPanel from './PricingSourcesPanel.svelte';

const source = {
  id: 'source-1',
  name: 'Example price list',
  format: 'prices',
  url: 'https://prices.example.test/list.json',
  enabled: true,
  etag: 'etag-1',
  updated_at: '2026-01-01T00:00:00Z'
};
const snapshot = {
  id: 'snapshot-1',
  sha256: 'a'.repeat(64),
  price_count: 1,
  currency: 'USD',
  fetched_at: '2026-01-01T00:00:00Z',
  document: {}
};

it('does not overwrite a pricing source changed while editing, even after the list refreshes', async () => {
  const updated = { ...source, name: 'New list', etag: 'etag-2', enabled: false };
  const list = vi.fn(() => ({ items: [updated] })).mockReturnValueOnce({ items: [source] });
  const [[header, version]] = Object.entries(ifMatch(source.etag));
  serve(
    routes({
      'GET /api/v1/pricing/sources': list,
      'PATCH /api/v1/pricing/sources/*': (request) =>
        request.headers.get(header) === version
          ? problem(412, 'Changed elsewhere', 'https://openllmproxy.dev/problems/etag_mismatch')
          : source
    }),
    ['usage', 'settings']
  );
  const { target, client } = mountWithState(PricingSourcesPanel, {}, { attach: true });
  await eventually(() => clickButton(target, 'Edit'));
  setFieldValue(findControl(target, 'Name'), 'My list');
  await client.invalidateQueries();
  clickButton(target, 'Save');
  await eventually(() => expect(target.textContent).toContain('This pricing source changed'));
  expect(target.textContent).toContain(updated.name);
});

it.each(['create', 'edit'])(
  'locks the pricing source during a pending %s and preserves a refused draft',
  async (mode) => {
    const reply = Promise.withResolvers<Response>();
    serve(
      routes({
        'GET /api/v1/pricing/sources': { items: [source] },
        'POST /api/v1/pricing/sources': () => reply.promise,
        'PATCH /api/v1/pricing/sources/*': () => reply.promise
      }),
      ['usage', 'settings']
    );
    const { target } = mountWithState(PricingSourcesPanel, {}, { attach: true });
    if (mode === 'edit') await eventually(() => clickButton(target, 'Edit'));
    else setFieldValue(findControl(target, 'Document URL'), source.url);
    const name = findControl(target, mode === 'edit' ? 'Name' : 'Source name');
    setFieldValue(name, 'My list');
    clickButton(target, mode === 'edit' ? 'Save' : 'Create pricing source');
    expect(name.matches(':disabled')).toBe(true);
    reply.resolve(problem(422, 'Choose another name.'));
    await eventually(() => expect(name.matches(':disabled')).toBe(false));
    expect(name.value).toBe('My list');
  }
);

it('reports a refused publication at the input that holds it', async () => {
  const reply = Promise.withResolvers<void>();
  const published = vi.fn();
  serve(
    async (request) => {
      if (request.url.includes('/snapshots?')) return json({ items: [snapshot], next_cursor: null });
      if (request.url.endsWith('/refresh'))
        return json({ snapshot, diff: { added_count: 0, changed_count: 0, removed_count: 0 }, skipped: [] });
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

  (await button('Refresh')).click();
  (await button('Publish…')).click();
  const publish = await button('Publish');
  setFieldValue(input('Overrides JSON'), '{"model":"example"}');
  publish.click();

  await eventually(() => expect(document.activeElement).toBe(input('Overrides JSON')));
  expect(reportedError(input('Overrides JSON'))).toBe('Overrides must be a JSON array of price entries.');
  expect(published).not.toHaveBeenCalled();

  setFieldValue(input('Overrides JSON'), '[]');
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
  expect(reportedError(input('Overrides JSON'))).toBeUndefined();
  expect(target.querySelector('[role="alert"]')).toBeNull();
  expect(published).toHaveBeenCalledExactlyOnceWith({ effective_at: null, overrides: [] });

  const scheduled = '2099-01-01T12:00';
  setFieldValue(effective, scheduled);
  publish.click();
  await eventually(() =>
    expect(published).toHaveBeenLastCalledWith({ effective_at: new Date(scheduled).toISOString(), overrides: [] })
  );
});
