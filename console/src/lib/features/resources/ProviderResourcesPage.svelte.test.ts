import { expect, it, onTestFinished } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  mountWithState,
  setFieldValue
} from '#test/mount.js';
import ProviderResourcesPage from './ProviderResourcesPage.svelte';

const retained = {
  id: 'context_cache_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
  kind: 'context_cache',
  provider_id: 'provider',
  provider_name: 'Vertex AI',
  api_key_id: 'key',
  api_key_name: 'prod-key',
  route: 'gemini-main',
  state: 'active',
  upstream_id: 'cachedContents/123',
  upstream_model: 'gemini-2.5-pro',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  retained_settlement: {
    state: 'evidence_missing',
    missing_evidence: true,
    remote_terminated: false,
    models: ['gemini-2.5-flash']
  }
};

it('blocks settlement writes on resources from the previous filters', async () => {
  Object.defineProperty(Element.prototype, 'scrollIntoView', {
    configurable: true,
    value: () => {}
  });
  onTestFinished(() => {
    Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  });
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname !== '/api/v1/provider-resources')
        return json({ items: [] });
      return url.searchParams.has('route')
        ? new Promise<Response>(() => {})
        : json({ items: [retained] });
    },
    ['read', 'configure', 'settings']
  );
  const { target } = mountWithState(ProviderResourcesPage, undefined, {
    attach: true
  });
  await eventually(() =>
    expect(findButton(target, 'Settlement controls')?.disabled).toBe(false)
  );
  clickButton(target, 'Settlement controls');
  await eventually(() =>
    expect(findButton(target, 'Reconcile')?.disabled).toBe(false)
  );

  const filters = target.querySelector<HTMLFormElement>(
    'form[aria-label="Provider resource filters"]'
  )!;
  setFieldValue(
    [...filters.querySelectorAll('label')]
      .find((label) => label.textContent?.trim() === 'Route')!
      .querySelector('input')!,
    'other'
  );
  filters.requestSubmit();

  await eventually(() => {
    expect(findButton(target, 'Settlement controls')?.disabled).toBe(true);
    expect(findButton(target, 'Reconcile')?.disabled).toBe(true);
  });
});
