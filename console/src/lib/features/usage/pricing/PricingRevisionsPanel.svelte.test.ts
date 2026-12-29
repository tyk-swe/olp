import { expect, it, vi } from 'vitest';
import { json, problem, serve } from '#lib/session/test/transport.js';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import PricingRevisionsPanel from './PricingRevisionsPanel.svelte';

function mountPanel(operations: ManagementOperation[], pending?: Promise<void>, failKinds = false) {
  const created = vi.fn<(body: unknown) => void>();
  serve(async (request) => {
    const path = new URL(request.url).pathname;
    if (request.method === 'POST') {
      created(await request.json());
      await pending;
      return json({ id: 'revision-1', revision: 1, prices: [] }, 201);
    }
    if (path === '/api/v1/auth/capabilities')
      return json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true });
    if (path === '/api/v1/provider-kinds')
      return failKinds
        ? problem(503, 'Capabilities unavailable')
        : json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
    if (path === '/api/v1/provider-vendors') return json([]);
    return json({ items: [], next_cursor: null });
  }, operations);
  const { target } = mountWithState(PricingRevisionsPanel, {}, { attach: true });
  return { target, created };
}

const submit = 'Create pricing revision';

it('keeps a tool fee edited after the submitted revision was sent', async () => {
  const response = Promise.withResolvers<void>();
  const { target, created } = mountPanel(['usage', 'settings'], response.promise);
  await eventually(() => expect(findButton(target, submit)?.disabled).toBe(false));
  setFieldValue(findControl(target, 'Upstream model'), 'example-model');
  clickButton(target, 'Add tool fee');
  setFieldValue(findControl(target, 'Tool name'), 'example_tool');
  const fee = () => findControl(target, 'Fee');
  setFieldValue(fee(), '0.01');
  clickButton(target, submit);
  await eventually(() =>
    expect(created).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ prices: [expect.objectContaining({ tool_calls: { example_tool: '0.01' } })] })
    )
  );
  setFieldValue(fee(), '0.02');
  response.resolve();
  await eventually(() => expect(findButton(target, submit)?.disabled).toBe(false));
  expect(fee().value).toBe('0.02');
});

it('retries provider kinds inline when capability loading fails', async () => {
  let attempts = 0;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true });
      if (path === '/api/v1/provider-kinds') {
        attempts += 1;
        if (attempts === 1) return problem(500, 'Capabilities service down');
        return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      }
      if (path === '/api/v1/provider-vendors') return json([]);
      return json({ items: [], next_cursor: null });
    },
    ['usage', 'settings']
  );

  const { target } = mountWithState(PricingRevisionsPanel, {}, { attach: true });
  const select = findControl(target, 'Provider kind', HTMLSelectElement);

  await eventually(() => {
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Capabilities service down');
  });
  expect(select.disabled).toBe(true);

  clickButton(target, 'Retry');

  await eventually(() => {
    expect(select.disabled).toBe(false);
    expect(select.textContent).toContain('OpenAI');
  });
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('announces provider capability errors as alerts linked to the provider kind select', async () => {
  const { target } = mountPanel(['usage', 'settings'], undefined, true);

  await eventually(() => {
    const select = findControl(target, 'Provider kind', HTMLSelectElement);
    const error = target.querySelector<HTMLElement>('.field-error[role="alert"]');
    expect(error?.textContent).toContain('Capabilities unavailable');
    expect(error?.id).toBeTruthy();
    expect(select.getAttribute('aria-invalid')).toBe('true');
    expect(select.getAttribute('aria-describedby')).toBe(error?.id);
  });
});

it('displays clear system provenance for system-attributed revisions', async () => {
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true });
      if (path === '/api/v1/provider-kinds') return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      if (path === '/api/v1/provider-vendors') return json([]);
      return json({
        items: [
          {
            id: 'revision-1',
            revision: 1,
            effective_at: '2026-01-01T00:00:00Z',
            created_by: null,
            created_at: '2026-01-01T00:00:00Z',
            source_snapshot_id: 'snapshot-1',
            source_name: 'Bundled reference catalog',
            price_count: 0,
            currency: null
          }
        ],
        next_cursor: null
      });
    },
    ['usage']
  );
  const { target } = mountWithState(PricingRevisionsPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Revision 1'));
  expect(target.textContent).toContain('System (automatic)');
  expect(target.textContent).toContain('Bundled reference catalog');
  expect(target.textContent).not.toContain('by null');
});

it('renders collapsed summary cards without loading prices, then fetches and caches detail on expand', async () => {
  const detailCalls = vi.fn<(path: string) => void>();
  const listUrls: string[] = [];
  serve(
    async (request) => {
      const url = new URL(request.url);
      const path = url.pathname;
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true });
      if (path === '/api/v1/provider-kinds') return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      if (path === '/api/v1/provider-vendors') return json([]);
      if (path === '/api/v1/pricing/revisions') {
        listUrls.push(url.search);
        return json({
          items: [
            {
              id: 'revision-42',
              revision: 42,
              effective_at: '2026-06-01T00:00:00Z',
              created_by: null,
              created_at: '2026-06-01T00:00:00Z',
              source_snapshot_id: 'snapshot-42',
              source_name: 'Bundled reference catalog',
              price_count: 751,
              currency: 'USD'
            }
          ],
          next_cursor: null
        });
      }
      if (path === '/api/v1/pricing/revisions/revision-42') {
        detailCalls(path);
        return json({
          id: 'revision-42',
          revision: 42,
          effective_at: '2026-06-01T00:00:00Z',
          created_by: null,
          created_at: '2026-06-01T00:00:00Z',
          source_snapshot_id: 'snapshot-42',
          source_name: 'Bundled reference catalog',
          price_count: 1,
          currency: 'USD',
          prices: [
            {
              provider_kind: 'openai',
              vendor_id: 'openai',
              provider_id: null,
              model: 'gpt-4o',
              operation: 'generation',
              input_per_million: '2.50',
              output_per_million: '10.00',
              currency: 'USD'
            }
          ]
        });
      }
      return json({ items: [], next_cursor: null });
    },
    ['usage']
  );

  const { target } = mountWithState(PricingRevisionsPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('751 entries'));

  expect(listUrls.length).toBeGreaterThan(0);
  expect(listUrls[0]).not.toContain('include_prices=true');
  expect(detailCalls).not.toHaveBeenCalled();
  expect(target.querySelector('table')).toBeNull();

  const details = target.querySelector<HTMLDetailsElement>('details.card');
  expect(details).not.toBeNull();
  details!.open = true;
  details!.dispatchEvent(new Event('toggle'));

  await eventually(() => expect(target.textContent).toContain('gpt-4o'));
  expect(detailCalls).toHaveBeenCalledExactlyOnceWith('/api/v1/pricing/revisions/revision-42');
  expect(target.querySelector('table')).not.toBeNull();

  // Collapsing unmounts the table; reopening reuses the cached detail without a second fetch.
  details!.open = false;
  details!.dispatchEvent(new Event('toggle'));
  await eventually(() => expect(target.querySelector('table')).toBeNull());

  details!.open = true;
  details!.dispatchEvent(new Event('toggle'));
  await eventually(() => expect(target.textContent).toContain('gpt-4o'));
  expect(detailCalls).toHaveBeenCalledOnce();
});

it('resolves revision authors and provider links across cards without duplicate lookup fetches', async () => {
  const userFetches = vi.fn();
  const providerFetches = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true });
      if (path === '/api/v1/provider-kinds') return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      if (path === '/api/v1/provider-vendors') return json([]);
      if (path === '/api/v1/users') {
        userFetches();
        return json({ items: [{ id: 'user-1', display_name: 'Clara Finance', email: 'clara@example.com' }] });
      }
      if (path === '/api/v1/providers') {
        providerFetches();
        return json({ items: [{ id: 'prov-1', name: 'OpenAI Primary' }] });
      }
      if (path === '/api/v1/pricing/revisions') {
        return json({
          items: [
            {
              id: 'rev-10',
              revision: 10,
              effective_at: '2026-06-01T00:00:00Z',
              created_by: 'user-1',
              created_at: '2026-06-01T00:00:00Z',
              price_count: 2,
              currency: 'USD'
            },
            {
              id: 'rev-9',
              revision: 9,
              effective_at: '2026-05-01T00:00:00Z',
              created_by: 'user-deleted',
              created_at: '2026-05-01T00:00:00Z',
              price_count: 0,
              currency: 'USD'
            }
          ],
          next_cursor: null
        });
      }
      if (path === '/api/v1/pricing/revisions/rev-10') {
        return json({
          id: 'rev-10',
          revision: 10,
          effective_at: '2026-06-01T00:00:00Z',
          created_by: 'user-1',
          created_at: '2026-06-01T00:00:00Z',
          price_count: 2,
          currency: 'USD',
          prices: [
            {
              provider_kind: 'openai',
              vendor_id: 'openai',
              provider_id: 'prov-1',
              model: 'gpt-4o',
              operation: 'generation',
              input_per_million: '2.50',
              output_per_million: '10.00',
              currency: 'USD'
            },
            {
              provider_kind: 'openai',
              vendor_id: 'openai',
              provider_id: 'prov-deleted',
              model: 'gpt-4o-mini',
              operation: 'generation',
              input_per_million: '0.15',
              output_per_million: '0.60',
              currency: 'USD'
            }
          ]
        });
      }
      return json({ items: [], next_cursor: null });
    },
    ['usage', 'read', 'access_read']
  );

  const { target } = mountWithState(PricingRevisionsPanel, {}, { attach: true });
  await eventually(() => {
    expect(target.textContent).toContain('Clara Finance');
    expect(target.textContent).toContain('user-deleted');
  });

  // Lookups are instantiated once in PricingRevisionsPanel, not once per PricingRevisionCard.
  expect(userFetches).toHaveBeenCalledOnce();
  expect(providerFetches).toHaveBeenCalledOnce();

  const details = target.querySelector<HTMLDetailsElement>('details.card')!;
  details.open = true;
  details.dispatchEvent(new Event('toggle'));

  await eventually(() => {
    expect(target.querySelector('a[href="/providers/prov-1"]')?.textContent?.trim()).toBe('OpenAI Primary');
    expect(target.textContent).toContain('prov-deleted');
  });
  const summary = details.querySelector('summary')!;
  expect(summary.textContent).toContain('Clara Finance');
  expect(summary.querySelector('button, a[href], input, select, textarea, [tabindex]')).toBeNull();
  const creator = details.querySelector<HTMLButtonElement>('.revision-body .entity-name button')!;
  creator.click();
  await eventually(() => expect(creator.getAttribute('aria-expanded')).toBe('true'));
  expect(details.open).toBe(true);
  expect(document.getElementById(creator.getAttribute('aria-controls')!)?.textContent).toContain('user-1');
  expect(target.querySelector('a[href="/providers/prov-deleted"]')?.classList.contains('mono')).toBe(true);
});

it('falls back to raw author and provider IDs without lookup fetches when user lacks read and access_read', async () => {
  const forbiddenPaths: string[] = [];
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/users' || path === '/api/v1/providers') forbiddenPaths.push(path);
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true });
      if (path === '/api/v1/provider-kinds') return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      if (path === '/api/v1/provider-vendors') return json([]);
      if (path === '/api/v1/pricing/revisions') {
        return json({
          items: [
            {
              id: 'rev-1',
              revision: 1,
              effective_at: '2026-06-01T00:00:00Z',
              created_by: 'user-restricted',
              created_at: '2026-06-01T00:00:00Z',
              price_count: 1,
              currency: 'USD'
            }
          ],
          next_cursor: null
        });
      }
      if (path === '/api/v1/pricing/revisions/rev-1') {
        return json({
          id: 'rev-1',
          revision: 1,
          effective_at: '2026-06-01T00:00:00Z',
          created_by: 'user-restricted',
          created_at: '2026-06-01T00:00:00Z',
          price_count: 1,
          currency: 'USD',
          prices: [
            {
              provider_kind: 'openai',
              vendor_id: 'openai',
              provider_id: 'prov-restricted',
              model: 'gpt-4o',
              operation: 'generation',
              input_per_million: '2.50',
              output_per_million: '10.00',
              currency: 'USD'
            }
          ]
        });
      }
      return json({ items: [], next_cursor: null });
    },
    ['usage']
  );

  const { target } = mountWithState(PricingRevisionsPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('user-restricted'));

  const details = target.querySelector<HTMLDetailsElement>('details.card')!;
  details.open = true;
  details.dispatchEvent(new Event('toggle'));

  await eventually(() => expect(target.textContent).toContain('prov-restricted'));
  expect(target.querySelector('a[href="/providers/prov-restricted"]')).toBeNull();
  expect(forbiddenPaths).toEqual([]);
});
