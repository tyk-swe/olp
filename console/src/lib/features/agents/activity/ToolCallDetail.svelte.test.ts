import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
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
  const { target } = mountWithState(ToolCallDetailPage, { callID: 'call' }, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  setFieldValue(findControl(target, 'Evidence SHA256 digest'), ` ${evidence.toUpperCase()} `);
  setFieldValue(findControl(target, 'Observed cost'), ' .123456789012 ');
  findControl(target, 'I reviewed the evidence and amounts').click();
  flushSync();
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

it('locks the reviewed resolution through refresh and keeps the draft editable after rejection', async () => {
  const first = Promise.withResolvers<Response>();
  const refresh = Promise.withResolvers<Response>();
  const settled = { id: 'call', status: 'settled' };
  const save = vi.fn().mockReturnValueOnce(first.promise).mockReturnValue(settled);
  const read = vi.fn().mockReturnValueOnce({ id: 'call', status: 'outcome_unknown' }).mockReturnValue(refresh.promise);
  serve(routes({ 'GET /api/v1/mcp-tool-calls/call': read, 'POST /api/v1/mcp-tool-calls/call/resolve': save }), [
    'read',
    'configure'
  ]);
  const { target } = mountWithState(ToolCallDetailPage, { callID: 'call' }, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  const evidence = 'a'.repeat(64);
  setFieldValue(findControl(target, 'Evidence SHA256 digest'), evidence);
  setFieldValue(findControl(target, 'Observed cost'), '0.25');
  setFieldValue(findControl(target, 'Observed charge'), '0.30');
  findControl(target, 'I reviewed the evidence and amounts').click();
  const expectLocked = (locked: boolean) => {
    const controls = [
      target.querySelector('select'),
      findControl(target, 'Evidence SHA256 digest'),
      findControl(target, 'Observed cost'),
      findControl(target, 'Observed charge'),
      findControl(target, 'I reviewed the evidence and amounts'),
      findButton(target, 'Resolve call')
    ];
    for (const control of controls) expect(control?.matches(':disabled')).toBe(locked);
  };

  clickButton(target, 'Resolve call');
  await eventually(() => expect(save).toHaveBeenCalledOnce());
  expectLocked(true);
  first.resolve(problem(422, 'Resolution rejected'));
  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain('Resolution rejected'));
  expectLocked(false);
  expect(findControl(target, 'Evidence SHA256 digest').value).toBe(evidence);
  expect(findControl(target, 'Observed cost').value).toBe('0.25');
  expect(findControl(target, 'Observed charge').value).toBe('0.30');
  expect(findControl(target, 'I reviewed the evidence and amounts').checked).toBe(true);

  clickButton(target, 'Resolve call');
  await eventually(() => expect(read).toHaveBeenCalledTimes(2));
  expectLocked(true);
  refresh.resolve(json(settled));
  await eventually(() => expect(target.textContent).toContain('Outcome Settled'));
});
