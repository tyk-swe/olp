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

  it('clears notice, problem, and action errors via clearFeedback without clearing reportedConflict', () => {
    const { value: operation } = mountState(() => useWizardOperation(() => true));

    operation.report('Stale', staleVersion);
    operation.check({ ok: false, fieldErrors: { endpoint: 'Enter the endpoint.' }, formError: 'Check the form.' });
    operation.announce('Connection succeeded');
    expect(operation.conflict).toBe(true);
    expect(operation.notice).toBe('Connection succeeded');
    expect(operation.error).toBe('Check the form.');
    expect(operation.fieldErrors.endpoint).toBe('Enter the endpoint.');

    operation.clearFeedback();

    expect(operation.notice).toBe('');
    expect(operation.error).toBe('');
    expect(operation.issues).toEqual([]);
    expect(operation.fieldErrors).toEqual({});
    expect(operation.conflict).toBe(true);
  });

  it('clears stale notice when validation runs via check', () => {
    const { value: operation } = mountState(() => useWizardOperation(() => true));

    operation.announce('Connection succeeded');
    const valid = operation.check({ ok: false, fieldErrors: { endpoint: 'Enter the endpoint.' } });

    expect(valid).toBe(false);
    expect(operation.notice).toBe('');
    expect(operation.fieldErrors.endpoint).toBe('Enter the endpoint.');
  });
});
