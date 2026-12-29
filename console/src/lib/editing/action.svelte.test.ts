import { describe, expect, it, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { mountState } from '#test/mount.js';
import { useAction } from './action.svelte';

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function establishUser(id: string) {
  authLifecycle.establishSession({
    user: {
      id,
      email: `${id}@example.test`,
      display_name: id,
      role: 'owner',
      access_scope: 'global',
      operations: ['read']
    },
    csrf_token: `csrf-${id}`
  });
}

describe('useAction', () => {
  it('passes a fresh AbortSignal to each run and completes without aborting', async () => {
    const { value: action } = mountState(() => useAction());
    const signals: AbortSignal[] = [];
    const accepted = vi.fn();

    const first = await action.run(async (signal) => {
      signals.push(signal);
      return 'first';
    }, accepted);
    const second = await action.run(async (signal) => {
      signals.push(signal);
      return 'second';
    }, accepted);

    expect(first).toBe(true);
    expect(second).toBe(true);
    expect(signals).toHaveLength(2);
    expect(signals[0]).not.toBe(signals[1]);
    expect(signals[0].aborted).toBe(false);
    expect(signals[1].aborted).toBe(false);
    expect(action.busy).toBe(false);
    expect(accepted).toHaveBeenNthCalledWith(1, 'first', expect.any(Function));
    expect(accepted).toHaveBeenNthCalledWith(2, 'second', expect.any(Function));
  });

  it('aborts the active signal on cancel(), unlocks busy immediately, and discards late resolutions', async () => {
    const { value: action } = mountState(() => useAction());
    const pending = deferred<string>();
    let capturedSignal: AbortSignal | undefined;
    const accepted = vi.fn();

    const runPromise = action.run((signal) => {
      capturedSignal = signal;
      return pending.promise;
    }, accepted);

    expect(action.busy).toBe(true);
    expect(capturedSignal?.aborted).toBe(false);

    action.cancel();

    expect(capturedSignal?.aborted).toBe(true);
    expect(action.busy).toBe(false);
    expect(action.error).toBe('');

    pending.resolve('stale');
    expect(await runPromise).toBe(false);
    expect(accepted).not.toHaveBeenCalled();
    expect(action.busy).toBe(false);
    expect(action.error).toBe('');
  });

  it('suppresses abort rejections on cancel() without recording error state', async () => {
    const { value: action } = mountState(() => useAction());
    let capturedSignal: AbortSignal | undefined;

    const runPromise = action.run(
      (signal) => {
        capturedSignal = signal;
        return new Promise<string>((_resolve, reject) => {
          signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
        });
      },
      undefined,
      { fallback: 'Request failed.' }
    );

    action.cancel();

    expect(capturedSignal?.aborted).toBe(true);
    expect(await runPromise).toBe(false);
    expect(action.busy).toBe(false);
    expect(action.error).toBe('');
    expect(action.conflict).toBe(false);
  });

  it('preserves a subsequent run controller and busy state when an older cancelled run settles late', async () => {
    const { value: action } = mountState(() => useAction());
    const firstPending = deferred<string>();
    const secondPending = deferred<string>();
    const signals: AbortSignal[] = [];
    const accepted = vi.fn();

    const firstRun = action.run((signal) => {
      signals.push(signal);
      return firstPending.promise;
    }, accepted);

    action.cancel();

    const secondRun = action.run((signal) => {
      signals.push(signal);
      return secondPending.promise;
    }, accepted);

    expect(signals).toHaveLength(2);
    expect(signals[0].aborted).toBe(true);
    expect(signals[1].aborted).toBe(false);
    expect(action.busy).toBe(true);

    // Settling the first run must not clear the second run's busy state or controller.
    firstPending.resolve('stale');
    expect(await firstRun).toBe(false);
    expect(action.busy).toBe(true);
    expect(accepted).not.toHaveBeenCalled();

    // Cancelling now must still abort the second run's controller.
    action.cancel();
    expect(signals[1].aborted).toBe(true);
    expect(action.busy).toBe(false);

    secondPending.resolve('also-cancelled');
    expect(await secondRun).toBe(false);
    expect(accepted).not.toHaveBeenCalled();
  });

  it('aborts the active signal on destroy and suppresses late settlements', async () => {
    const { value: action, unmount } = mountState(() => useAction());
    let capturedSignal: AbortSignal | undefined;
    const accepted = vi.fn();

    const runPromise = action.run((signal) => {
      capturedSignal = signal;
      return new Promise<string>((_resolve, reject) => {
        signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
      });
    }, accepted);

    expect(capturedSignal?.aborted).toBe(false);
    await unmount();

    expect(capturedSignal?.aborted).toBe(true);
    expect(await runPromise).toBe(false);
    expect(accepted).not.toHaveBeenCalled();
    expect(action.error).toBe('');
  });

  it('aborts the active signal on principal change and suppresses late settlements', async () => {
    establishUser('user-a');
    const { value: action } = mountState(() => useAction());
    const pending = deferred<string>();
    let capturedSignal: AbortSignal | undefined;
    const accepted = vi.fn();

    const runPromise = action.run((signal) => {
      capturedSignal = signal;
      return pending.promise;
    }, accepted);

    expect(capturedSignal?.aborted).toBe(false);
    establishUser('user-b');

    expect(capturedSignal?.aborted).toBe(true);
    expect(action.busy).toBe(false);

    pending.resolve('stale-principal');
    expect(await runPromise).toBe(false);
    expect(accepted).not.toHaveBeenCalled();
    expect(action.error).toBe('');
  });
});
