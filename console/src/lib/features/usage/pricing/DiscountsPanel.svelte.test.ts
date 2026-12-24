import { expect, it, vi } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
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

it('shows an inline retry control when provider kinds fail and re-enables the field after recovery', async () => {
  let attempts = 0;
  serve(
    routes({
      '/api/v1/provider-kinds': () => {
        attempts += 1;
        if (attempts === 1) return problem(500, 'Provider kinds unavailable');
        return { items: [{ kind: 'openai', label: 'OpenAI' }] };
      },
      '/api/v1/provider-vendors': [],
      '/api/v1/pricing/discounts': { items: [], next_cursor: null }
    }),
    ['usage', 'settings']
  );

  const { target } = mountWithState(DiscountsPanel, {}, { attach: true });
  const select = findControl(target, 'Provider kind', HTMLSelectElement);

  await eventually(() => {
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Provider kinds unavailable');
  });
  expect(select.disabled).toBe(true);

  findButton(target, 'Retry')!.click();

  await eventually(() => {
    expect(select.disabled).toBe(false);
    expect(select.textContent).toContain('OpenAI');
  });
  expect(target.querySelector('[role="alert"]')).toBeNull();
});
