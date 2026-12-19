import { expect, it, vi } from 'vitest';
import { MutationIntent, MutationIntents } from './mutationIntent.js';

it('drops the pending submission when reset', async () => {
  const intent = new MutationIntent();
  const keys: string[] = [];
  const failing = vi.fn(async (_input: { name: string }, requestId: string) => {
    keys.push(requestId);
    throw new Error('response lost');
  });
  await expect(intent.submit({ name: 'policy' }, failing)).rejects.toThrow('response lost');
  intent.reset();
  const send = vi.fn(async (_input: { name: string }, requestId: string) => {
    keys.push(requestId);
    return 'saved';
  });
  await intent.submit({ name: 'policy' }, send);
  expect(keys).toHaveLength(2);
  expect(keys[1]).not.toBe(keys[0]);
});

it('keeps each bulk row request ID until that row succeeds', async () => {
  const intents = new MutationIntents();
  const input = { name: 'policy' };
  const lost = new Error('response lost');
  const send = vi.fn(async (_input: typeof input, requestId: string) => requestId).mockRejectedValueOnce(lost);

  await expect(intents.submit('first-row', input, send)).rejects.toBe(lost);
  const failedRequestId = send.mock.calls[0][1];
  const successfulRequestId = await intents.submit('second-row', input, send);
  expect(failedRequestId).toBeTruthy();
  expect(successfulRequestId).not.toBe(failedRequestId);

  await expect(intents.submit('first-row', input, send)).resolves.toBe(failedRequestId);
  await expect(intents.submit('second-row', input, send)).resolves.not.toBe(successfulRequestId);
});
