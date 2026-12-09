import { expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import ToolCallDetailPage from './ToolCallDetailPage.svelte';

it('resolves held amounts from the call screen and shows the resulting recorded outcome', async () => {
  const resolve = vi.fn();
  const evidence = 'c'.repeat(64);
  serve(
    routes({
      'POST /api/v1/mcp-tool-calls/call/resolve': async (request) => {
        resolve(await request.json());
        return json({ id: 'call', status: 'settled' });
      },
      'GET /api/v1/mcp-tool-calls/call': () => ({
        id: 'call',
        status: resolve.mock.calls.length ? 'settled' : 'outcome_unknown',
        remaining_cost: resolve.mock.calls.length ? '0' : '2'
      })
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(ToolCallDetailPage, { callID: 'call' });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  setFieldValue(findControl(target, 'Evidence SHA256 digest'), evidence);
  setFieldValue(findControl(target, 'Observed cost'), '0.123456789012');
  submitForm(target);
  await eventually(() =>
    expect(resolve).toHaveBeenCalledWith({
      outcome: 'settled',
      evidence_digest: evidence,
      observed_cost: '0.123456789012',
      observed_charge: '0'
    })
  );
  await eventually(() => expect(target.textContent).toContain('Outcome Settled'));
  expect(target.querySelector('form')).toBeNull();
  expect(target.textContent).toContain('"remaining_cost": "0"');
});
