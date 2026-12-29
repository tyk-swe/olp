import { describe, expect, it, vi } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { getProvider, providerKeys, type Provider } from '#lib/domain/providers/api.js';
import type { ActionFeedback } from '#lib/editing/action.svelte.js';
import { overviewKeys } from '#lib/features/overview/api.js';
import { discoverProviderModels } from '../models/models.js';
import { refreshProviderModels } from './refreshProviderModels.js';

vi.mock('#lib/domain/providers/api.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('#lib/domain/providers/api.js')>();
  return { ...actual, getProvider: vi.fn() };
});

vi.mock('../models/models.js', () => ({ discoverProviderModels: vi.fn() }));

function makeProvider(overrides: Partial<Provider> = {}): Provider {
  return { id: 'prov-1', name: 'OpenAI', kind: 'openai', etag: 'etag-1', model_count: 2, ...overrides } as Provider;
}

function createFakeAction() {
  let lastError = '';
  let lastKey = '';
  const run = vi.fn(
    async <T>(
      send: (signal: AbortSignal) => Promise<T>,
      accept?: (value: T, current: () => boolean) => void | Promise<void>,
      feedback: ActionFeedback<never> = {}
    ): Promise<boolean> => {
      lastKey = feedback.key ?? '';
      lastError = '';
      try {
        const value = await send(new AbortController().signal);
        await accept?.(value, () => true);
        return true;
      } catch (cause) {
        lastError = feedback.failure ? feedback.failure(cause, 'send') : String(cause);
        return false;
      }
    }
  );
  return {
    run,
    get error() {
      return lastError;
    },
    get key() {
      return lastKey;
    }
  };
}

describe('refreshProviderModels', () => {
  it('fetches, discovers, invalidates all four query keys, toasts, and calls onSuccess', async () => {
    const provider = makeProvider({ id: 'prov-1', model_count: 1 });
    const updated = makeProvider({ id: 'prov-1', model_count: 3, etag: 'etag-2' });
    vi.mocked(getProvider).mockResolvedValueOnce(provider);
    vi.mocked(discoverProviderModels).mockResolvedValueOnce(updated);

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockResolvedValue(undefined);
    const onSuccess = vi.fn();

    const ok = await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-1',
      isCurrent: () => true,
      key: 'refresh-models',
      onSuccess
    });

    expect(ok).toBe(true);
    expect(action.key).toBe('refresh-models');
    expect(getProvider).toHaveBeenCalledWith('prov-1');
    expect(discoverProviderModels).toHaveBeenCalledWith(provider);
    expect(invalidateQueries.mock.calls.map(([arg]) => arg)).toEqual([
      { queryKey: providerKeys.summaries },
      { queryKey: providerKeys.modelCatalog },
      { queryKey: providerKeys.modelsOf('prov-1') },
      { queryKey: overviewKeys.root }
    ]);
    expect(toasts.items.map((item) => item.message)).toEqual(['Models refreshed.']);
    expect(onSuccess).toHaveBeenCalledTimes(1);
  });

  it('shows the zero-model toast when discovery returns model_count of 0', async () => {
    const provider = makeProvider({ id: 'prov-zero' });
    const updated = makeProvider({ id: 'prov-zero', model_count: 0 });
    vi.mocked(getProvider).mockResolvedValueOnce(provider);
    vi.mocked(discoverProviderModels).mockResolvedValueOnce(updated);

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockResolvedValue(undefined);
    const onSuccess = vi.fn();

    await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-zero',
      isCurrent: () => true,
      key: 'refresh-provider-models',
      onSuccess
    });

    expect(invalidateQueries).toHaveBeenCalledTimes(4);
    expect(toasts.items.map((item) => item.message)).toEqual(['No models found. Add models manually.']);
    expect(onSuccess).toHaveBeenCalledTimes(1);
  });

  it('uses the fallback error message and skips side effects when discovery fails', async () => {
    const provider = makeProvider({ id: 'prov-err' });
    vi.mocked(getProvider).mockResolvedValueOnce(provider);
    vi.mocked(discoverProviderModels).mockRejectedValueOnce('unexpected failure');

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockResolvedValue(undefined);
    const onSuccess = vi.fn();

    const ok = await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-err',
      isCurrent: () => true,
      key: 'refresh-models',
      onSuccess
    });

    expect(ok).toBe(false);
    expect(action.error).toBe('Models could not be refreshed.');
    expect(invalidateQueries).not.toHaveBeenCalled();
    expect(toasts.items).toEqual([]);
    expect(onSuccess).not.toHaveBeenCalled();
  });

  it('aborts before discoverProviderModels when isCurrent() becomes false after getProvider', async () => {
    let current = true;
    const provider = makeProvider({ id: 'prov-stale-1' });
    vi.mocked(getProvider).mockImplementationOnce(async () => {
      current = false;
      return provider;
    });

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockResolvedValue(undefined);
    const onSuccess = vi.fn();

    await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-stale-1',
      isCurrent: () => current,
      key: 'refresh-models',
      onSuccess
    });

    expect(discoverProviderModels).not.toHaveBeenCalled();
    expect(invalidateQueries).not.toHaveBeenCalled();
    expect(toasts.items).toEqual([]);
    expect(onSuccess).not.toHaveBeenCalled();
  });

  it('aborts before invalidations when isCurrent() becomes false after discoverProviderModels', async () => {
    let current = true;
    const provider = makeProvider({ id: 'prov-stale-2' });
    const updated = makeProvider({ id: 'prov-stale-2', model_count: 2 });
    vi.mocked(getProvider).mockResolvedValueOnce(provider);
    vi.mocked(discoverProviderModels).mockImplementationOnce(async () => {
      current = false;
      return updated;
    });

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockResolvedValue(undefined);
    const onSuccess = vi.fn();

    await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-stale-2',
      isCurrent: () => current,
      key: 'refresh-models',
      onSuccess
    });

    expect(discoverProviderModels).toHaveBeenCalledTimes(1);
    expect(invalidateQueries).not.toHaveBeenCalled();
    expect(toasts.items).toEqual([]);
    expect(onSuccess).not.toHaveBeenCalled();
  });

  it('aborts before notify and onSuccess when isCurrent() becomes false during invalidations', async () => {
    let current = true;
    const provider = makeProvider({ id: 'prov-stale-3' });
    const updated = makeProvider({ id: 'prov-stale-3', model_count: 2 });
    vi.mocked(getProvider).mockResolvedValueOnce(provider);
    vi.mocked(discoverProviderModels).mockResolvedValueOnce(updated);

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockImplementation(async () => {
      current = false;
    });
    const onSuccess = vi.fn();

    await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-stale-3',
      isCurrent: () => current,
      key: 'refresh-provider-models',
      onSuccess
    });

    expect(invalidateQueries).toHaveBeenCalledTimes(4);
    expect(toasts.items).toEqual([]);
    expect(onSuccess).not.toHaveBeenCalled();
  });

  it('does not invalidate, toast, or call onSuccess when discoverProviderModels resolves to undefined', async () => {
    const provider = makeProvider({ id: 'prov-undef' });
    vi.mocked(getProvider).mockResolvedValueOnce(provider);
    vi.mocked(discoverProviderModels).mockResolvedValueOnce(undefined as unknown as Provider);

    const action = createFakeAction();
    const invalidateQueries = vi.fn().mockResolvedValue(undefined);
    const onSuccess = vi.fn();

    await refreshProviderModels({
      action,
      queryClient: { invalidateQueries },
      providerId: 'prov-undef',
      isCurrent: () => true,
      key: 'refresh-provider-models',
      onSuccess
    });

    expect(invalidateQueries).not.toHaveBeenCalled();
    expect(toasts.items).toEqual([]);
    expect(onSuccess).not.toHaveBeenCalled();
  });
});
