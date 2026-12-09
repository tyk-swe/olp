import { expect, it, onTestFinished } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProviderResourcesPage from './ProviderResourcesPage.svelte';
import { providerResource } from './test/fixtures';

const retained = providerResource({ created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' });

it('blocks settlement writes on resources from the previous filters', async () => {
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, value: () => {} });
  onTestFinished(() => {
    Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  });
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname !== '/api/v1/provider-resources') return json({ items: [] });
      return url.searchParams.has('route') ? new Promise<Response>(() => {}) : json({ items: [retained] });
    },
    ['read', 'configure', 'settings']
  );
  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(findButton(target, 'Settlement controls')?.disabled).toBe(false));
  clickButton(target, 'Settlement controls');
  await eventually(() => expect(findButton(target, 'Reconcile')?.disabled).toBe(false));

  const filters = target.querySelector<HTMLFormElement>('form[aria-label="Provider resource filters"]')!;
  setFieldValue(findControl(filters, 'Route'), 'other');
  filters.requestSubmit();

  await eventually(() => {
    expect(findButton(target, 'Settlement controls')?.disabled).toBe(true);
    expect(findButton(target, 'Reconcile')?.disabled).toBe(true);
  });
});
