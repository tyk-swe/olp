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
