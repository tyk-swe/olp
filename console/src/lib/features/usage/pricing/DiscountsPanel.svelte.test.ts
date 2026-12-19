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
