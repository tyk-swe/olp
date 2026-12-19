import { describe, expect, it } from 'vitest';
import { ApiProblem } from '#lib/management/http.js';
import { mountState } from '#test/mount.js';
import { useWizardOperation } from './operation.svelte';

const staleVersion = new ApiProblem({
  type: 'https://openllmproxy.dev/problems/etag_mismatch',
  title: 'Stale version',
  status: 412
});

describe('useWizardOperation', () => {
  it('clears conflict via resolveConflict', async () => {
    const { value: operation } = mountState(() => useWizardOperation(() => true));

    await operation.run('save', () => Promise.reject(staleVersion));
    expect(operation.conflict).toBe(true);
    operation.resolveConflict();
    expect(operation.conflict).toBe(false);
  });
});
