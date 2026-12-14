import { expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import DiscountsPanel from './DiscountsPanel.svelte';

it('clears the prior vendor when the provider kind changes', async () => {
  const published = vi.fn();
  serve(
    routes({
      '/api/v1/provider-kinds': {
        items: [
          { kind: 'openai', label: 'First' },
          { kind: 'anthropic', label: 'Second' }
        ]
      },
      '/api/v1/provider-vendors': [{ id: 'vendor', connector: 'openai', name: 'First vendor' }],
      'POST /api/v1/pricing/discounts': async (request) => {
        published(await request.json());
        return problem(422, 'Discount refused');
      }
    }),
    ['usage', 'settings']
  );
  const { target } = mountWithState(DiscountsPanel, {}, { attach: true });
  await eventually(() => expect(target.querySelector('option[value="vendor"]')).not.toBeNull());
  setFieldValue(findControl(target, 'Vendor scope', HTMLSelectElement), 'vendor');
  setFieldValue(findControl(target, 'Provider kind', HTMLSelectElement), 'anthropic');
  setFieldValue(findControl(target, 'Multiplier'), '0.9');
  findButton(target, 'Publish discount')!.click();
  await eventually(() =>
    expect(published).toHaveBeenCalledWith(expect.objectContaining({ provider_kind: 'anthropic', vendor_id: null }))
  );
});

it('publishes only a complete discount and reports a refusal at its input', async () => {
  const reply = Promise.withResolvers<void>();
  const published = vi.fn<(body: unknown) => void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'POST') {
        published(await request.json());
        await reply.promise;
        return json(
          {
            title: 'Invalid request',
            status: 422,
            errors: { multiplier: [{ code: 'invalid', message: 'Use a non-negative decimal.' }] }
          },
          422
        );
      }
      if (path === '/api/v1/auth/capabilities') return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (path === '/api/v1/provider-kinds') return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      if (path === '/api/v1/provider-vendors') return json([]);
      return json({ items: [], next_cursor: null });
    },
    ['usage', 'settings']
  );
  const { target } = mountWithState(DiscountsPanel, {}, { attach: true });
  const publish = () => findButton(target, 'Publish discount')!;
  await eventually(() => expect(publish().disabled).toBe(false));
  const multiplier = findControl(target, 'Multiplier');
  const effective = findControl(target, 'Effective at');

  publish().click();
  await eventually(() => expect(document.activeElement).toBe(multiplier));
  expect(reportedError(multiplier)).toBe('Enter a multiplier.');

  setFieldValue(multiplier, 'ninety');
  Object.defineProperty(effective, 'validity', { configurable: true, value: { badInput: true } });
  publish().click();
  await eventually(() => expect(document.activeElement).toBe(effective));
  expect(target.textContent).toContain('Enter a complete date and time, or leave it blank.');
  expect(published).not.toHaveBeenCalled();

  Object.defineProperty(effective, 'validity', { configurable: true, value: { badInput: false } });
  publish().click();
  await eventually(() => expect(published).toHaveBeenCalledOnce());
  expect(multiplier.matches(':disabled')).toBe(true);
  reply.resolve();
  await eventually(() => expect(reportedError(multiplier)).toBe('Use a non-negative decimal.'));
  expect(multiplier.matches(':disabled')).toBe(false);
  expect(effective.getAttribute('aria-invalid')).toBeNull();
  expect(target.querySelector('[role="alert"]')).toBeNull();
  expect(published).toHaveBeenCalledExactlyOnceWith({
    provider_kind: 'openai',
    vendor_id: null,
    provider_id: null,
    multiplier: 'ninety'
  });
});
