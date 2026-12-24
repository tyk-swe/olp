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
            prices: []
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
