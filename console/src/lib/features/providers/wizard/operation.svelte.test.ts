import { describe, expect, it, vi } from 'vitest';
import { ApiProblem } from '#lib/management/http.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { mountState } from '#test/mount.js';
import { useWizardOperation } from './operation.svelte';

const staleVersion = new ApiProblem({
  type: 'https://openllmproxy.dev/problems/etag_mismatch',
  title: 'Stale version',
  status: 412
});

describe('useWizardOperation', () => {
  it('resets conflict from both run and report when the authenticated principal changes', async () => {
    const listeners: Array<() => void> = [];
    vi.spyOn(authLifecycle, 'onPrincipalChange').mockImplementation(
      (listener) => {
        listeners.push(listener);
        return () => {};
      }
    );
    const { value: operation } = mountState(() =>
      useWizardOperation(() => true)
    );

    await operation.run('save', () => Promise.reject(staleVersion));
    expect(operation.conflict).toBe(true);
    expect(operation.error).toBe('');

    for (const listener of listeners) listener();
    expect(operation.conflict).toBe(false);

    operation.report('Stale', staleVersion);
    expect(operation.conflict).toBe(true);

    for (const listener of listeners) listener();
    expect(operation.conflict).toBe(false);
  });

  it('clears conflict via resolveConflict', async () => {
    const { value: operation } = mountState(() =>
      useWizardOperation(() => true)
    );

    await operation.run('save', () => Promise.reject(staleVersion));
    expect(operation.conflict).toBe(true);
    operation.resolveConflict();
    expect(operation.conflict).toBe(false);
  });
});
