import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import TaskDetailPage from './TaskDetailPage.svelte';

it('serializes remote status fetching and cancellation', async () => {
  const status = Promise.withResolvers<Response>();
  const cancelled = Promise.withResolvers<Response>();
  const reads = vi.fn(() => status.promise);
  const cancels = vi.fn(() => cancelled.promise);
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/remote')) return reads();
      if (path.endsWith('/cancel')) return cancels();
      return json({ state: 'submitted', remote_fees: [], callback_models: [], callback_tools: [] });
    },
    ['read', 'configure']
  );
  onTestFinished(() => {
    status.resolve(json({ id: 'task', status: { state: 'working' } }));
    cancelled.resolve(json({ id: 'task', status: { state: 'canceled' } }));
  });
  const { target } = mountWithState(TaskDetailPage, { taskID: 'task' });
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Fetch remote status')).toBeDefined());
  button('Cancel remote task')?.click();
  flushSync();
  button('Fetch remote status')?.click();
  await eventually(() => expect(reads).toHaveBeenCalledOnce());
  expect(button('Confirm cancel remote task')?.disabled).toBe(true);
  button('Confirm cancel remote task')?.click();
  expect(cancels).not.toHaveBeenCalled();
  status.resolve(json({ id: 'task', status: { state: 'working' } }));
  await eventually(() => expect(button('Confirm cancel remote task')?.disabled).toBe(false));
  button('Confirm cancel remote task')?.click();
  await eventually(() => expect(cancels).toHaveBeenCalledOnce());
  expect(button('Fetch remote status')?.disabled).toBe(true);
  button('Fetch remote status')?.click();
  expect(reads).toHaveBeenCalledOnce();
  cancelled.resolve(json({ id: 'task', status: { state: 'canceled' } }));
  await eventually(() => expect(target.textContent).toContain('Remote state canceled'));
  await eventually(() => expect(button('Fetch remote status')?.disabled).toBe(false));
});

it('keeps the task on screen while it refreshes', async () => {
  const held = Promise.withResolvers<Response>();
  const task = () =>
    json({
      state: 'submitted',
      project_id: 'sample-project',
      remote_fees: [],
      callback_models: [],
      callback_tools: []
    });
  const read = vi.fn((): Response | Promise<Response> => task());
  serve(() => read());
  const { target } = mountWithState(TaskDetailPage, { taskID: 'task' });
  await eventually(() => expect(target.textContent).toContain('sample-project'));

  read.mockImplementationOnce(() => held.promise);
  findButton(target, 'Refresh')?.click();
  await eventually(() => expect(read).toHaveBeenCalledTimes(2));
  flushSync();
  expect(target.textContent).toContain('sample-project');
  held.resolve(task());
  await eventually(() => expect(findButton(target, 'Refresh')?.disabled).toBe(false));
});
